param(
    [Parameter(Mandatory = $true)][string]$Version,
    [string]$SourceRoot = (Split-Path -Parent $PSScriptRoot),
    [string]$OutputDirectory = "",
    [string]$InstallerPath = ""
)
$ErrorActionPreference = 'Stop'
Set-StrictMode -Version Latest
if ($Version -notmatch '^\d+\.\d+(?:\.\d+)?$') { throw 'Invalid release version.' }
$root = [IO.Path]::GetFullPath($SourceRoot).TrimEnd('\')
if (-not $OutputDirectory) { $OutputDirectory = Join-Path (Split-Path -Parent $PSScriptRoot) 'outputs' }
$out = [IO.Path]::GetFullPath($OutputDirectory)
if (-not $InstallerPath) { $InstallerPath = Join-Path $out ("JTSN_Setup_v{0}.exe" -f $Version) }
if (-not (Test-Path -LiteralPath $InstallerPath -PathType Leaf)) { throw "Installer is missing: $InstallerPath" }
New-Item -ItemType Directory -Path $out -Force | Out-Null
$zip = Join-Path $out ("JTSN_v{0}_FULL_SOURCE.zip" -f $Version)
$prefix = "JTSN_v{0}_FULL_SOURCE/" -f $Version
Add-Type -AssemblyName System.IO.Compression
Add-Type -AssemblyName System.IO.Compression.FileSystem
$archiveStream = [IO.File]::Open($zip, [IO.FileMode]::Create)
$archive = [IO.Compression.ZipArchive]::new($archiveStream, [IO.Compression.ZipArchiveMode]::Create)
try {
    foreach ($item in @('app', 'installer', '.github', 'scripts', 'README.md', ('RELEASE_NOTES_v' + $Version + '.md'), 'RELEASE_POLICY.md', '.gitignore', '.gitattributes')) {
        $path = Join-Path $root $item
        if (-not (Test-Path -LiteralPath $path)) { continue }
        $files = if (Test-Path -LiteralPath $path -PathType Container) { @(Get-ChildItem -LiteralPath $path -File -Recurse -Force) } else { @(Get-Item -LiteralPath $path -Force) }
        foreach ($file in $files) {
            $relative = $file.FullName.Substring($root.Length).TrimStart('\').Replace('\','/')
            # Preserve executable runtime assets such as app/assets/tesseract/tesseract.exe.
            if ($relative -match '^installer/core/' -or $relative -match '^(app|installer)/[^/]+\.exe$' -or
                $relative -match '^app/build/' -or $file.Extension -in @('.zip','.tmp','.log') -or $file.Name -match '^(coverage|profile)\.') { continue }
            [IO.Compression.ZipFileExtensions]::CreateEntryFromFile($archive, $file.FullName, $prefix + $relative, [IO.Compression.CompressionLevel]::Optimal) | Out-Null
        }
    }
} finally { $archive.Dispose(); $archiveStream.Dispose() }
$hashFile = Join-Path $out ("JTSN_v{0}_SHA256SUMS.txt" -f $Version)
$lines = foreach ($file in @($InstallerPath, $zip)) {
    $hash = (Get-FileHash -LiteralPath $file -Algorithm SHA256).Hash.ToLowerInvariant()
    "$hash  $([IO.Path]::GetFileName($file))"
}
[IO.File]::WriteAllLines($hashFile, $lines, [Text.UTF8Encoding]::new($false))
[IO.File]::WriteAllText(($InstallerPath + '.sha256.txt'), ($lines[0] + [Environment]::NewLine), [Text.UTF8Encoding]::new($false))
Write-Host "Packaged installer, rebuildable source and SHA-256 files in $out"