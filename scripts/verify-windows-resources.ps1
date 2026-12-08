param([string]$SourceRoot = (Split-Path -Parent $PSScriptRoot))
$ErrorActionPreference = 'Stop'
Set-StrictMode -Version Latest
$repo = [IO.Path]::GetFullPath($SourceRoot)
$metadataPath = Join-Path $repo 'scripts/windows-resources.json'
if (-not (Test-Path -LiteralPath $metadataPath -PathType Leaf)) { throw 'Windows resource metadata is missing. Run scripts/update-windows-resources.ps1.' }
$metadata = Get-Content -LiteralPath $metadataPath -Raw | ConvertFrom-Json
if ($metadata.generator -ne 'github.com/akavel/rsrc@v0.10.2' -or $metadata.architecture -ne 'amd64' -or @($metadata.resources).Count -ne 2) { throw 'Unexpected Windows resource generator metadata.' }
function Get-ManifestHash([string]$Path) {
    $canonical = [IO.File]::ReadAllText($Path).Replace("`r`n", "`n").Trim()
    $algorithm = [Security.Cryptography.SHA256]::Create()
    try { return ([BitConverter]::ToString($algorithm.ComputeHash([Text.Encoding]::UTF8.GetBytes($canonical)))).Replace('-', '').ToLowerInvariant() }
    finally { $algorithm.Dispose() }
}
foreach ($entry in $metadata.resources) {
    foreach ($kind in @('manifest', 'icon', 'resource')) {
        $path = [IO.Path]::GetFullPath((Join-Path $repo $entry.$kind))
        if (-not $path.StartsWith(($repo.TrimEnd('\') + '\'), [StringComparison]::OrdinalIgnoreCase)) { throw 'Resource input is outside the source directory.' }
        $actual = if ($kind -eq 'manifest') { Get-ManifestHash $path } else { (Get-FileHash -LiteralPath $path -Algorithm SHA256).Hash.ToLowerInvariant() }
        $expected = $entry.($kind + 'Sha256')
        if ($actual -ne $expected) { throw "Windows resource is stale: $($entry.$kind). Run scripts/update-windows-resources.ps1 after changing a manifest or icon." }
    }
    $manifest = [IO.File]::ReadAllText((Join-Path $repo $entry.manifest)).Replace("`r`n", "`n").Trim()
    $binary = [Text.Encoding]::UTF8.GetString([IO.File]::ReadAllBytes((Join-Path $repo $entry.resource))).Replace("`r`n", "`n")
    if (-not $binary.Contains($manifest) -or -not $binary.Contains('PerMonitorV2') -or -not $binary.Contains('Microsoft.Windows.Common-Controls')) {
        throw "The current DPI/Common Controls manifest was not embedded in $($entry.resource)."
    }
}
Write-Host 'Windows resources verified: current manifests and icons for app and installer.'