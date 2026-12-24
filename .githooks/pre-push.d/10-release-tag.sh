#!/bin/bash
#
# pre-push.d/10-release-tag: 推 master 時自動建遞增版號 tag 並推送 (v0.0.1 -> v0.0.2)。
#
# 邏輯集中在 `inf hooks run pre-push/release-tag` (~/.config/inf/hooks/)；
# 沒裝 inf 或失敗時不擋下 push。

set -uo pipefail

command -v inf >/dev/null 2>&1 || exit 0
inf hooks run pre-push/release-tag "$@" || true
exit 0
