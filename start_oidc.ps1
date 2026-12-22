Set-Location $PSScriptRoot
$env:OIDC_ISSUER='http://localhost:8081/realms/commons'
$env:OIDC_AUDIENCE='commons-api'
$env:OIDC_JWKS_URL='http://localhost:8081/realms/commons/protocol/openid-connect/certs'
$env:DEV_AUTH='0'
Write-Host "Starting API with OIDC config..."
Write-Host "OIDC_ISSUER=$env:OIDC_ISSUER"
Write-Host "OIDC_AUDIENCE=$env:OIDC_AUDIENCE"
Write-Host "OIDC_JWKS_URL=$env:OIDC_JWKS_URL"
Write-Host "DEV_AUTH=$env:DEV_AUTH"
if (-not $env:DATABASE_URL) {
    throw 'Set DATABASE_URL before starting the API.'
}
go run ./cmd/api
