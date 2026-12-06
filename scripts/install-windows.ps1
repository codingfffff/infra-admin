$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $PSScriptRoot
Push-Location -LiteralPath $root
try {
    npm.cmd ci
    if ($LASTEXITCODE -ne 0) { throw 'npm ci failed.' }
    $setup = Join-Path $PSScriptRoot 'enable-local-domain.ps1'
    $identity = [Security.Principal.WindowsIdentity]::GetCurrent()
    $principal = [Security.Principal.WindowsPrincipal]::new($identity)
    if ($principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
        & $setup
    } else {
        $powershell = Join-Path $env:SystemRoot 'System32\WindowsPowerShell\v1.0\powershell.exe'
        $child = Start-Process -FilePath $powershell -Verb RunAs `
            -ArgumentList @('-NoProfile', '-ExecutionPolicy', 'Bypass', '-File', ('"' + $setup + '"')) `
            -WindowStyle Hidden -PassThru -Wait
        if ($child.ExitCode -ne 0) { throw 'Could not set the local domain. Check the hosts file or run enable-local-domain.ps1 in an administrator PowerShell.' }
    }
    Write-Output 'Start Infra Console with go run ./cmd/webgate, then open http://infra-admin.com.'
} finally {
    Pop-Location
}
