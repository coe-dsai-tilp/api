#!/usr/bin/env pwsh
cd 'G:\final_api_backend\api'
$env:DEV_AUTH = '1'
$env:DATABASE_URL = 'postgres://postgres:test@localhost:5433/commons_dev?sslmode=disable'
Write-Host "Starting API with DEV_AUTH=1..."
Write-Host "DEV_AUTH=$env:DEV_AUTH"
Write-Host "DATABASE_URL=$env:DATABASE_URL"
& .\api.exe
