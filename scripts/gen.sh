#!/usr/bin/env bash
set -euo pipefail

mkdir -p gen/catalogpb

protoc \
  --go_out=gen/catalogpb --go_opt=paths=source_relative \
  --go-grpc_out=gen/catalogpb --go-grpc_opt=paths=source_relative \
  -I proto \
  proto/catalog.proto

echo "Successfully generated gRPC stubs in gen/catalogpb/"