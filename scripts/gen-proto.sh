#!/usr/bin/env bash
set -euo pipefail

PROTO_DIR="api/proto"
OUT_DIR="api/gen/go"

mkdir -p "${OUT_DIR}"

protoc \
  -I "${PROTO_DIR}" \
  --go_out="${OUT_DIR}" \
  --go_opt=paths=source_relative \
  --go-grpc_out="${OUT_DIR}" \
  --go-grpc_opt=paths=source_relative \
  "${PROTO_DIR}/antport/v1/types.proto" \
  "${PROTO_DIR}/antport/v1/control.proto" \
  "${PROTO_DIR}/antport/v1/management.proto"

echo "Protobuf Go code generated under ${OUT_DIR}"
