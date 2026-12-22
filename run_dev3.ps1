#!/usr/bin/env pwsh
Set-Location $PSScriptRoot
$env:DATABASE_URL = if ($env:DATABASE_URL) { $env:DATABASE_URL } else { 'postgres://postgres@localhost:5432/commons_dev?sslmode=disable' }
$env:DEV_AUTH = '1'
Write-Host "Starting API with DEV_AUTH=1..."
Write-Host "DEV_AUTH=$env:DEV_AUTH"
go run ./cmd/api
