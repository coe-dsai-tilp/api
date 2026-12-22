#!/usr/bin/env pwsh
Set-Location $PSScriptRoot
$env:OIDC_ISSUER = 'http://localhost:8081/realms/commons'
$env:OIDC_AUDIENCE = 'commons-api'
$env:OIDC_JWKS_URL = 'http://localhost:8081/realms/commons/protocol/openid-connect/certs'
$env:DEV_AUTH = '0'
Write-Host "OIDC_ISSUER=$env:OIDC_ISSUER"
Write-Host "OIDC_AUDIENCE=$env:OIDC_AUDIENCE"
Write-Host "OIDC_JWKS_URL=$env:OIDC_JWKS_URL"
Write-Host "DEV_AUTH=$env:DEV_AUTH"
New-Item -ItemType Directory -Force -Path bin | Out-Null
go build -o bin/api.exe ./cmd/api
Write-Host "Build complete"
