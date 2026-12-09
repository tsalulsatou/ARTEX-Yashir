#!/usr/bin/env bash
# Dev mode: run the backend (:5210) + traffic proxy (:5211) together with the frontend next dev (:5173).
# The frontend reverse-proxies /api to the backend; Ctrl-C exits everything.
#
# For the single-binary mode (frontend embedded), see the "Single binary" section of the README; it does not use this script.
set -euo pipefail
cd "$(dirname "$0")"

# On exit, kill all child processes in this process group (backend + frontend).
cleanup() { kill 0 2>/dev/null || true; }
trap cleanup EXIT INT TERM

# Backend (plain go run, frontend not embedded); the concurrent work agent count is configured under "System Settings".
# Run this script as your own user: the backend then starts with agent isolation degraded, which it logs in a
# banner and shows in the web UI (agents run as you and can read the keys, config and database credentials).
# Agent isolation needs Linux and a root server; use the Docker image for it. As root, a failed isolation
# self-test stops the start (server/isolation.go).
go run ./cmd/artex -addr :5210 -proxy 127.0.0.1:5211 &

# Frontend hot reload (Vite/Next dev server, /api reverse-proxied to :5210).
( cd web && npm run dev ) &

echo "[dev] backend :5210 / proxy :5211 / frontend http://localhost:5173  (Ctrl-C to exit)"
wait
