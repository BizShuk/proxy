package proxy

import (
	"os"
	"path/filepath"
	"strings"
)

// EmbeddingConfig locates the local embedding workers. Ollama is always at its
// default address and the Gemini key comes from GEMINI_API_KEY.
type EmbeddingConfig struct {
	// PersonViTCommand is the reid_embed.py command line, without --socket.
	PersonViTCommand []string `mapstructure:"personvit_command"`
}

// expandHome resolves a leading "~/" in every argument, since no shell does it.
func expandHome(args []string) []string {
	home, err := os.UserHomeDir()
	if err != nil {
		return args
	}
	expanded := make([]string, len(args))
	for index, arg := range args {
		expanded[index] = arg
		if rest, found := strings.CutPrefix(arg, "~/"); found {
			expanded[index] = filepath.Join(home, rest)
		}
	}
	return expanded
}
