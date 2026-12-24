#!/bin/bash
#
# pre-push.d/30-npm-install: 推 master 時在背景跑 pnpm run install 裝本專案的指令 (package.json 有宣告才跑)。
#
# 邏輯集中在 `inf hooks run pre-push/npm-install` (~/.config/inf/hooks/)；
# 排在 40-npm-deploy 之前, 兩者依序執行。

set -uo pipefail

command -v inf >/dev/null 2>&1 || exit 0
inf hooks run pre-push/npm-install "$@" || true
exit 0
