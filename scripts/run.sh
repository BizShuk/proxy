#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
APP_CONFIG_DIR="${HOME}/.config/proxy"
EXAMPLE_SETTINGS="${ROOT_DIR}/config/example/settings.example.json"
EXAMPLE_ENV="${ROOT_DIR}/config/example/.env.example"

mkdir -p "${APP_CONFIG_DIR}/data" "${APP_CONFIG_DIR}/logs"

if [ ! -e "${APP_CONFIG_DIR}/settings.json" ] && [ -f "${EXAMPLE_SETTINGS}" ]; then
  cp "${EXAMPLE_SETTINGS}" "${APP_CONFIG_DIR}/settings.json"
fi

if [ ! -e "${APP_CONFIG_DIR}/.env" ] && [ -f "${EXAMPLE_ENV}" ]; then
  cp "${EXAMPLE_ENV}" "${APP_CONFIG_DIR}/.env"
  chmod 600 "${APP_CONFIG_DIR}/.env"
fi

mkdir -p "${ROOT_DIR}/tmp"
ln -sfn "${APP_CONFIG_DIR}" "${ROOT_DIR}/tmp/config"
