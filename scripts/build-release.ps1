param(
    [string]$Version = "",
    [string]$OutputDirectory = "",
    [string]$GoCommand = "go",
    [switch]$SkipSourceVerification
)

$ErrorActionPreference = "Stop"
Set-StrictMode -Version Latest
$repo = [IO.Path]::GetFullPath((Split-Path -Parent $PSScriptRoot))
if (-not $OutputDirectory) { $OutputDirectory = Join-Path $repo "outputs" }
$out = [IO.Path]::GetFullPath($OutputDirectory)
& (Join-Path $PSScriptRoot 'verify-windows-resources.ps1') -SourceRoot $repo
$appSource = Get-Content -LiteralPath (Join-Path $repo "app/main.go") -Raw
$installerSource = Get-Content -LiteralPath (Join-Path $repo "installer/main.go") -Raw
$appMatch = [regex]::Match($appSource, 'const appVersion = "([0-9]+\.[0-9]+(?:\.[0-9]+)?)"')
$installerMatch = [regex]::Match($installerSource, 'launcherVersion\s*=\s*"([0-9]+\.[0-9]+(?:\.[0-9]+)?)"')
if (-not $appMatch.Success -or -not $installerMatch.Success) { throw "Source version declarations were not found." }
if (-not $Version) { $Version = $appMatch.Groups[1].Value }
if ($Version -notmatch '^\d+\.\d+(?:\.\d+)?$') { throw "Version must contain numbers separated by dots." }
if ($appMatch.Groups[1].Value -ne $Version -or $installerMatch.Groups[1].Value -ne $Version) {
    throw "Requested version $Version does not match both application and installer source versions."
}
$resolvedGo = (Get-Command $GoCommand -ErrorAction Stop).Source
$goVersion = & $resolvedGo version
if ($LASTEXITCODE -ne 0) { throw "Go could not be started." }
Write-Host "Building JTSN $Version with $goVersion"

function Invoke-CheckedGo {
    param([string[]]$Arguments)
    & $resolvedGo @Arguments
    if ($LASTEXITCODE -ne 0) { throw "Go command failed ($LASTEXITCODE): $($Arguments -join ' ')" }
}
function Remove-OwnedStage {
    param([string]$Path, [string]$Parent)
    $resolved = [IO.Path]::GetFullPath($Path).TrimEnd('\')
    $boundary = [IO.Path]::GetFullPath($Parent).TrimEnd('\') + '\'
    if (-not $resolved.StartsWith($boundary, [StringComparison]::OrdinalIgnoreCase) -or
        -not ([IO.Path]::GetFileName($resolved)).StartsWith('JTSN-build-')) {
        throw "Refusing to remove a path outside the temporary build directory: $resolved"
    }
    Remove-Item -LiteralPath $resolved -Recurse -Force
}

$tempRoot = [IO.Path]::GetFullPath([IO.Path]::GetTempPath())
$stage = Join-Path $tempRoot ("JTSN-build-" + [guid]::NewGuid().ToString("N"))
New-Item -ItemType Directory -Path $stage -Force | Out-Null
New-Item -ItemType Directory -Path $out -Force | Out-Null
try {
    # Build an isolated snapshot; tracked legacy core executables are never deleted.
    foreach ($item in @('app', 'scripts', '.github', 'README.md', ('RELEASE_NOTES_v' + $Version + '.md'), 'RELEASE_POLICY.md', '.gitignore', '.gitattributes')) {
        $source = Join-Path $repo $item
        if (Test-Path -LiteralPath $source) { Copy-Item -LiteralPath $source -Destination $stage -Recurse -Force }
    }
    $stageInstaller = Join-Path $stage 'installer'
    New-Item -ItemType Directory -Path $stageInstaller -Force | Out-Null
    Get-ChildItem -LiteralPath (Join-Path $repo 'installer') -Force | Where-Object {
        $_.Name -ne 'core' -and $_.Extension -ne '.exe'
    } | ForEach-Object { Copy-Item -LiteralPath $_.FullName -Destination $stageInstaller -Recurse -Force }
    $coreDirectory = Join-Path $stageInstaller 'core'
    New-Item -ItemType Directory -Path $coreDirectory -Force | Out-Null
    $core = Join-Path $coreDirectory ("JTSN_v{0}.exe" -f $Version)
    Push-Location (Join-Path $stage 'app')
    try {
        Invoke-CheckedGo -Arguments @('test', '-buildvcs=false', './...')
        Invoke-CheckedGo -Arguments @('vet', '-buildvcs=false', './...')
        Invoke-CheckedGo -Arguments @('build', '-buildvcs=false', '-trimpath', '-ldflags', '-s -w -H windowsgui', '-o', $core, '.')
    } finally { Pop-Location }
    $coreHash = (Get-FileHash -LiteralPath $core -Algorithm SHA256).Hash.ToLowerInvariant()
    $stageMain = Join-Path $stageInstaller 'main.go'
    $text = Get-Content -LiteralPath $stageMain -Raw
    $hashPattern = 'expectedCoreSHA\s*=\s*"[0-9a-f]{64}"'
    if ([regex]::Matches($text, $hashPattern).Count -ne 1) { throw 'Expected exactly one embedded core SHA declaration.' }
    $text = [regex]::Replace($text, $hashPattern, ('expectedCoreSHA = "{0}"' -f $coreHash))
    [IO.File]::WriteAllText($stageMain, $text, [Text.UTF8Encoding]::new($false))
    if (@(Get-ChildItem -LiteralPath $coreDirectory -Filter '*.exe').Count -ne 1) { throw 'Installer must contain exactly one core executable.' }
    $setup = Join-Path $out ("JTSN_Setup_v{0}.exe" -f $Version)
    Push-Location $stageInstaller
    try {
        Invoke-CheckedGo -Arguments @('test', '-buildvcs=false', './...')
        Invoke-CheckedGo -Arguments @('vet', '-buildvcs=false', './...')
        Invoke-CheckedGo -Arguments @('build', '-buildvcs=false', '-trimpath', '-ldflags', '-s -w -H windowsgui', '-o', $setup, '.')
    } finally { Pop-Location }
    & (Join-Path $PSScriptRoot 'package-release.ps1') -Version $Version -SourceRoot $stage -OutputDirectory $out -InstallerPath $setup
    if (-not $SkipSourceVerification) {
        & (Join-Path $PSScriptRoot 'verify-source-package.ps1') -Version $Version -SourceArchive (Join-Path $out ("JTSN_v{0}_FULL_SOURCE.zip" -f $Version)) -InstallerPath $setup -GoCommand $resolvedGo
    }
    Write-Host "Verified release files: $out"
} finally {
    if (Test-Path -LiteralPath $stage) { Remove-OwnedStage -Path $stage -Parent $tempRoot }
}