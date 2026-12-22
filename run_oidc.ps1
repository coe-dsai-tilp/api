#!/usr/bin/env pwsh
cd 'G:\final_api_backend\api'
$env:DATABASE_URL = 'postgres://postgres:test@localhost:5433/commons_dev?sslmode=disable'
$env:OIDC_ISSUER = 'http://localhost:8081/realms/commons'
$env:OIDC_AUDIENCE = 'commons-api'
$env:OIDC_JWKS_URL = 'http://localhost:8081/realms/commons/protocol/openid-connect/certs'
$env:DEV_AUTH = '0'
Write-Host "Starting API with OIDC + DB config..."
Write-Host "DATABASE_URL=$env:DATABASE_URL"
Write-Host "OIDC_ISSUER=$env:OIDC_ISSUER"
Write-Host "OIDC_AUDIENCE=$env:OIDC_AUDIENCE"
Write-Host "OIDC_JWKS_URL=$env:OIDC_JWKS_URL"
Write-Host "DEV_AUTH=$env:DEV_AUTH"
& .\api.exe
