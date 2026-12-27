package embedding

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/bizshuk/proxy/model"
	"github.com/bizshuk/proxy/svc/media"
)

const (
	PERSONVIT_MODEL      = "personvit"
	PERSONVIT_DIMENSIONS = 384

	PERSONVIT_LOAD_TIMEOUT = 120 * time.Second
	PERSONVIT_STOP_TIMEOUT = 2 * time.Second
	PERSONVIT_RETRY_AFTER  = 5 * time.Second
	PERSONVIT_MAX_REPLY    = 1 << 20
)

type sidecarState string

const (
	SIDECAR_IDLE    sidecarState = "idle"
	SIDECAR_LOADING sidecarState = "loading"
	SIDECAR_READY   sidecarState = "ready"
	SIDECAR_CLOSED  sidecarState = "closed"
)

// PersonViT embeds cropped person images through surf_eye's reid_embed.py, so
// its vectors stay comparable with the ones surf_eye stores. The process starts
// on the first request and then stays loaded.
type PersonViT struct {
	command []string
	socket  string

	mu      sync.Mutex
	state   sidecarState
	process *exec.Cmd
	exited  chan struct{}

	inference sync.Mutex // the sidecar serves one connection at a time
}

// NewPersonViT takes the sidecar command without its --socket flag. An empty
// command leaves the model listed but not ready.
func NewPersonViT(command []string) *PersonViT {
	return &PersonViT{
		command: command,
		socket:  filepath.Join(os.TempDir(), fmt.Sprintf("proxy-personvit-%d.sock", os.Getpid())),
		state:   SIDECAR_IDLE,
	}
}

func (p *PersonViT) Info() ModelInfo {
	return ModelInfo{
		ID: PERSONVIT_MODEL, Object: "model", Runtime: RUNTIME_LOCAL,
		Modalities: []Modality{MODALITY_IMAGE}, MaxDimensions: PERSONVIT_DIMENSIONS,
	}
}

func (p *PersonViT) Embed(ctx context.Context, items []Item, _ int) (Result, error) {
	if err := p.ensureReady(); err != nil {
		return Result{}, err
	}
	p.inference.Lock()
	defer p.inference.Unlock()

	ctx, cancel := context.WithTimeout(ctx, BACKEND_TIMEOUT)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", p.socket)
	if err != nil {
		return Result{}, model.NewUpstreamError("PersonViT worker is unreachable.", err)
	}
	defer conn.Close()
	// Closing the connection is what unblocks I/O when the client goes away.
	defer context.AfterFunc(ctx, func() { conn.Close() })()

	vectors := make([][]float32, len(items))
	for index, item := range items {
		vector, err := embedPerson(conn, index, item.Parts[0].Image)
		if err != nil {
			return Result{}, err
		}
		vectors[index] = vector
	}
	return Result{Vectors: vectors}, nil
}

func (p *PersonViT) Status(context.Context) string {
	if len(p.command) == 0 {
		return "not_configured"
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return string(p.state)
}

// Close stops the sidecar and prevents another start.
func (p *PersonViT) Close() {
	p.mu.Lock()
	process, exited := p.process, p.exited
	p.state = SIDECAR_CLOSED
	p.mu.Unlock()
	if process == nil {
		return
	}
	_ = process.Process.Signal(syscall.SIGTERM)
	select {
	case <-exited:
	case <-time.After(PERSONVIT_STOP_TIMEOUT):
		_ = process.Process.Kill()
		<-exited
	}
}

func (p *PersonViT) ensureReady() error {
	if len(p.command) == 0 {
		return model.NewNotReadyError("personvit is not configured; set embeddings.personvit_command.", nil)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	switch p.state {
	case SIDECAR_READY:
		return nil
	case SIDECAR_CLOSED:
		return model.NewNotReadyError("personvit is shutting down.", nil)
	case SIDECAR_IDLE:
		if err := p.start(); err != nil {
			return model.NewNotReadyError("personvit worker cannot start.", err)
		}
	}
	return &model.ProxyError{
		Kind: model.ERROR_UNAVAILABLE, Status: 503, Code: model.CODE_MODEL_NOT_READY,
		Message: "personvit is loading; retry shortly.", RetryAfter: PERSONVIT_RETRY_AFTER,
	}
}

// start launches the sidecar and returns before the model is loaded. The caller
// holds p.mu.
func (p *PersonViT) start() error {
	_ = os.Remove(p.socket)
	args := append(append([]string{}, p.command[1:]...), "--socket", p.socket)
	process := exec.Command(p.command[0], args...)
	process.Stderr = os.Stderr
	stdout, err := process.StdoutPipe()
	if err != nil {
		return err
	}
	if err := process.Start(); err != nil {
		return err
	}
	p.process, p.exited, p.state = process, make(chan struct{}), SIDECAR_LOADING
	go p.supervise(process, stdout, p.exited)
	return nil
}

// supervise marks the sidecar ready once it says so, and idle once it exits, so
// the next request starts a new one.
func (p *PersonViT) supervise(process *exec.Cmd, stdout io.Reader, exited chan struct{}) {
	startedAt := time.Now()
	loadTimer := time.AfterFunc(PERSONVIT_LOAD_TIMEOUT, func() { _ = process.Process.Kill() })
	reader := bufio.NewReader(stdout)
	line, _ := reader.ReadString('\n')
	loadTimer.Stop()
	if strings.TrimSpace(line) == "ready" {
		p.transition(SIDECAR_LOADING, SIDECAR_READY)
		slog.Info("personvit worker ready", "pid", process.Process.Pid, "load_ms", time.Since(startedAt).Milliseconds())
		_, _ = io.Copy(io.Discard, reader)
	} else {
		_ = process.Process.Kill()
	}
	err := process.Wait()
	_ = os.Remove(p.socket)

	p.mu.Lock()
	expected := p.state == SIDECAR_CLOSED
	if !expected {
		p.state = SIDECAR_IDLE
	}
	p.process = nil
	p.mu.Unlock()
	if !expected {
		slog.Error("personvit worker exited", "pid", process.Process.Pid, "command", p.command[0],
			"uptime_ms", time.Since(startedAt).Milliseconds(), "error", err)
	}
	close(exited)
}

func (p *PersonViT) transition(from, to sidecarState) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.state == from {
		p.state = to
	}
}

// embedPerson runs one round trip of the reid_embed.py socket protocol: a
// little-endian length, JSON metadata, then raw BGR pixels; the reply is a
// length and JSON.
func embedPerson(conn io.ReadWriter, index int, img *media.Image) ([]float32, error) {
	pixels, width, height, err := img.BGR()
	if err != nil {
		return nil, err
	}
	meta, err := json.Marshal(map[string]int{
		"frame_idx": index, "width": width, "height": height, "byte_len": len(pixels),
	})
	if err != nil {
		return nil, fmt.Errorf("encode personvit request: %w", err)
	}
	request := binary.LittleEndian.AppendUint32(nil, uint32(len(meta)))
	request = append(append(request, meta...), pixels...)
	if _, err := conn.Write(request); err != nil {
		return nil, model.NewUpstreamError("PersonViT worker closed the connection.", err)
	}

	var size uint32
	if err := binary.Read(conn, binary.LittleEndian, &size); err != nil {
		return nil, model.NewUpstreamError("PersonViT worker did not reply.", err)
	}
	if size > PERSONVIT_MAX_REPLY {
		return nil, model.NewUpstreamError("PersonViT worker sent an oversized reply.", errors.New("invalid frame length"))
	}
	body := make([]byte, size)
	if _, err := io.ReadFull(conn, body); err != nil {
		return nil, model.NewUpstreamError("PersonViT worker sent a partial reply.", err)
	}
	var reply struct {
		OK        bool      `json:"ok"`
		Embedding []float32 `json:"embedding"`
	}
	if err := json.Unmarshal(body, &reply); err != nil {
		return nil, model.NewUpstreamError("PersonViT worker sent invalid JSON.", err)
	}
	if !reply.OK {
		// The sidecar does not say why; its only documented input limit is 16 px.
		return nil, model.NewRequestError(model.CODE_INVALID_IMAGE,
			fmt.Sprintf("personvit cannot embed input[%d] (%dx%d); each side must be at least 16 px.", index, width, height), nil)
	}
	return reply.Embedding, nil
}
