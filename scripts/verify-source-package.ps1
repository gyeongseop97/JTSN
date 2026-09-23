param(
    [Parameter(Mandatory = $true)][string]$Version,
    [Parameter(Mandatory = $true)][string]$SourceArchive,
    [Parameter(Mandatory = $true)][string]$InstallerPath,
    [string]$GoCommand = 'go'
)
$ErrorActionPreference = 'Stop'
Set-StrictMode -Version Latest
if ($Version -notmatch '^\d+\.\d+(?:\.\d+)?$') { throw 'Invalid release version.' }
$tempRoot = [IO.Path]::GetFullPath([IO.Path]::GetTempPath()).TrimEnd('\')
$stage = Join-Path $tempRoot ('JTSN-source-check-' + [guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Path $stage -Force | Out-Null
try {
    Expand-Archive -LiteralPath $SourceArchive -DestinationPath $stage
    $root = Join-Path $stage ("JTSN_v{0}_FULL_SOURCE" -f $Version)
    if (-not (Test-Path -LiteralPath (Join-Path $root 'app/assets/tesseract/tesseract.exe') -PathType Leaf)) { throw 'Source package is missing the Tesseract runtime.' }
    $out = Join-Path $stage 'rebuilt'
    & (Join-Path $root 'scripts/build-release.ps1') -Version $Version -OutputDirectory $out -GoCommand $GoCommand -SkipSourceVerification
    $rebuilt = Join-Path $out ("JTSN_Setup_v{0}.exe" -f $Version)
    $originalHash = (Get-FileHash -LiteralPath $InstallerPath -Algorithm SHA256).Hash
    $rebuiltHash = (Get-FileHash -LiteralPath $rebuilt -Algorithm SHA256).Hash
    if ($originalHash -ne $rebuiltHash) { throw 'Rebuilt installer differs from the original installer.' }
    Write-Host "Source ZIP rebuild verified: installer SHA-256 $($rebuiltHash.ToLowerInvariant())"
} finally {
    $resolved = [IO.Path]::GetFullPath($stage).TrimEnd('\')
    if (-not $resolved.StartsWith(($tempRoot + '\'), [StringComparison]::OrdinalIgnoreCase) -or
        -not ([IO.Path]::GetFileName($resolved)).StartsWith('JTSN-source-check-')) { throw "Refusing to remove unexpected verification directory: $resolved" }
    if (Test-Path -LiteralPath $resolved) { Remove-Item -LiteralPath $resolved -Recurse -Force }
}