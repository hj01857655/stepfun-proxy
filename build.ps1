$ErrorActionPreference = "Stop"
Set-Location $PSScriptRoot
gofmt -w main.go
go build -trimpath -ldflags="-s -w" -o stepfun-proxy.exe .
Write-Output "Built: $PSScriptRoot\stepfun-proxy.exe"
