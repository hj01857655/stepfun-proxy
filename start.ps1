$ErrorActionPreference = "Stop"
Set-Location $PSScriptRoot

if (-not $env:STEPFUN_API_KEY -and -not (Test-Path ".\data\api-key.txt")) {
    Write-Error "缺少 StepFun API Key。请设置 STEPFUN_API_KEY，或把 Key 写入 data\api-key.txt。"
    exit 1
}

if (-not (Test-Path ".\stepfun-proxy.exe")) {
    go build -trimpath -ldflags="-s -w" -o stepfun-proxy.exe .
}

& ".\stepfun-proxy.exe" @args
