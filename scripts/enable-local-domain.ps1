$ErrorActionPreference = 'Stop'
$domain = 'infra-admin.com'
$path = Join-Path $env:SystemRoot 'System32\drivers\etc\hosts'
$found = $false
foreach ($line in Get-Content -LiteralPath $path) {
    $record = (($line -split '#', 2)[0]).Trim()
    $fields = $record -split '\s+'
    if ($fields.Length -lt 2) {
        continue
    }
    $names = $fields[1..($fields.Length - 1)] | ForEach-Object { $_.TrimEnd('.') }
    if ($domain -notin $names) {
        continue
    }
    if ($fields[0] -ne '127.0.0.1') {
        throw "$domain already points to $($fields[0]) in $path. Review that entry first."
    }
    $found = $true
}
if (!$found) {
    $newline = [Environment]::NewLine
    [IO.File]::AppendAllText($path, "$newline" + "127.0.0.1 $domain" + "$newline", [Text.UTF8Encoding]::new($false))
}
Write-Output "http://$domain is mapped to 127.0.0.1 on this Windows PC."
