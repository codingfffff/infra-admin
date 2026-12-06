param([string]$ProjectRoot = (Split-Path -Parent $PSScriptRoot))

$ErrorActionPreference = 'Stop'
$principal = [Security.Principal.WindowsPrincipal]::new([Security.Principal.WindowsIdentity]::GetCurrent())
if (!$principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
    throw 'Run this script in an administrator PowerShell.'
}

$data = Join-Path $ProjectRoot 'sshm-web-data'
$exe = Join-Path $ProjectRoot 'dist\windows-amd64\infra-admin.exe'
$token = Join-Path $data 'hosts-sync.token'
$pidFile = Join-Path $data 'hosts-sync.pid'
if (!(Test-Path -LiteralPath $token -PathType Leaf)) {
    throw 'Configure the server hosts write token before starting synchronization.'
}
if (Test-Path -LiteralPath $pidFile) {
    $prior = 0
    if ([int]::TryParse((Get-Content -Raw -LiteralPath $pidFile).Trim(), [ref]$prior)) {
        $running = Get-Process -Id $prior -ErrorAction SilentlyContinue
        if ($running -and $running.Path -eq $exe) {
            return
        }
    }
}

$path = Join-Path $env:SystemRoot 'System32\drivers\etc\hosts'
$backup = Join-Path $data 'hosts-before-sync.bak'
if (!(Test-Path -LiteralPath $backup)) {
    Copy-Item -LiteralPath $path -Destination $backup
}
$env:SSHM_MANAGED_URL = 'http://127.0.0.1:8788'
$env:SSHM_MANAGED_TOKEN_FILE = $token
$env:SSHM_MANAGED_SYNC_STATE = Join-Path $data 'hosts-sync-state.json'
$agent = Start-Process -FilePath $exe -WorkingDirectory $ProjectRoot -WindowStyle Hidden -ArgumentList @('hosts', 'watch', '--interval', '5s') -RedirectStandardOutput (Join-Path $data 'hosts-sync.out.log') -RedirectStandardError (Join-Path $data 'hosts-sync.err.log') -PassThru
Set-Content -LiteralPath $pidFile -Value $agent.Id -Encoding ascii
