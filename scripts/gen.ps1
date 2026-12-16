$ErrorActionPreference = "Stop"

New-Item -ItemType Directory -Force -Path "gen/catalogpb" | Out-Null

protoc `
  --go_out=gen/catalogpb --go_opt=paths=source_relative `
  --go-grpc_out=gen/catalogpb --go-grpc_opt=paths=source_relative `
  -I proto `
  proto/catalog.proto

Write-Host "Successfully generated gRPC stubs in gen/catalogpb/" -ForegroundColor Green