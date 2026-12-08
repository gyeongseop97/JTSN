param(
    [string]$RsrcCommand = 'rsrc',
    [string]$GoCommand = 'go'
)
$ErrorActionPreference = 'Stop'
Set-StrictMode -Version Latest
$repo = [IO.Path]::GetFullPath((Split-Path -Parent $PSScriptRoot))
$tool = (Get-Command $RsrcCommand -ErrorAction Stop).Source
$go = (Get-Command $GoCommand -ErrorAction Stop).Source
$toolInfo = & $go version -m $tool
if ($LASTEXITCODE -ne 0 -or ($toolInfo -join "`n") -notmatch 'mod\s+github.com/akavel/rsrc\s+v0\.10\.2\s') {
    throw 'Use the pinned generator: go install github.com/akavel/rsrc@v0.10.2'
}
$resources = @(
    @{ Manifest = 'app/app.manifest'; Icon = 'app/jtsn.ico'; Resource = 'app/rsrc_windows_amd64.syso' },
    @{ Manifest = 'installer/app.manifest'; Icon = 'installer/assets/JTSN.ico'; Resource = 'installer/rsrc_windows_amd64.syso' }
)
function Get-ManifestHash([string]$Path) {
    $canonical = [IO.File]::ReadAllText($Path).Replace("`r`n", "`n").Trim()
    $algorithm = [Security.Cryptography.SHA256]::Create()
    try { return ([BitConverter]::ToString($algorithm.ComputeHash([Text.Encoding]::UTF8.GetBytes($canonical)))).Replace('-', '').ToLowerInvariant() }
    finally { $algorithm.Dispose() }
}
$records = foreach ($resource in $resources) {
    & $tool -arch amd64 -manifest (Join-Path $repo $resource.Manifest) -ico (Join-Path $repo $resource.Icon) -o (Join-Path $repo $resource.Resource)
    if ($LASTEXITCODE -ne 0) { throw "Resource generation failed: $($resource.Resource)" }
    [ordered]@{
        manifest = $resource.Manifest
        manifestSha256 = (Get-ManifestHash (Join-Path $repo $resource.Manifest))
        icon = $resource.Icon
        iconSha256 = (Get-FileHash -LiteralPath (Join-Path $repo $resource.Icon) -Algorithm SHA256).Hash.ToLowerInvariant()
        resource = $resource.Resource
        resourceSha256 = (Get-FileHash -LiteralPath (Join-Path $repo $resource.Resource) -Algorithm SHA256).Hash.ToLowerInvariant()
    }
}
$metadata = [ordered]@{ generator = 'github.com/akavel/rsrc@v0.10.2'; architecture = 'amd64'; resources = @($records) }
[IO.File]::WriteAllText((Join-Path $PSScriptRoot 'windows-resources.json'), ($metadata | ConvertTo-Json -Depth 4) + [Environment]::NewLine, [Text.UTF8Encoding]::new($false))
& (Join-Path $PSScriptRoot 'verify-windows-resources.ps1')