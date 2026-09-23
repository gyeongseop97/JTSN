param(
    [string]$InputPath,
    [string]$OutputPath,
    [ValidateSet('word','powerpoint','excel')][string]$Kind,
    [string]$ManifestPath,
    [switch]$Cleanup
)
$ErrorActionPreference = 'Stop'
[Console]::OutputEncoding = [System.Text.UTF8Encoding]::new($false)

Add-Type @"
using System;
using System.Runtime.InteropServices;
public static class JTSNOfficeIdentity {
    [DllImport("user32.dll")]
    public static extern uint GetWindowThreadProcessId(IntPtr hwnd, out uint processId);
}
"@

function Write-JTSNManifest($State) {
    if ([string]::IsNullOrWhiteSpace($ManifestPath)) { return }
    $temp = $ManifestPath + '.' + [Guid]::NewGuid().ToString('N') + '.tmp'
    try {
        [IO.File]::WriteAllText($temp, ($State | ConvertTo-Json -Depth 4), [Text.UTF8Encoding]::new($false))
        Move-Item -LiteralPath $temp -Destination $ManifestPath -Force
    } finally {
        if (Test-Path -LiteralPath $temp) { Remove-Item -LiteralPath $temp -Force }
    }
}

function Get-JTSNProcessIdentity([long]$WindowHandle) {
    [uint32]$officeProcessId = 0
    [void][JTSNOfficeIdentity]::GetWindowThreadProcessId([IntPtr]$WindowHandle, [ref]$officeProcessId)
    if ($officeProcessId -eq 0) { throw 'Office 실행 정보를 확인하지 못했습니다.' }
    $process = Get-Process -Id $officeProcessId -ErrorAction Stop
    return @{
        Pid = [int]$officeProcessId
        Started = $process.StartTime.ToUniversalTime().Ticks.ToString()
        Hwnd = $WindowHandle
        Name = $process.ProcessName
    }
}

function Restore-JTSNOfficeSettings($Office, $State) {
    if (-not $State.SettingsActive) { return $true }
    $restored = $true
    # Only revert values still set to our overrides. Do not overwrite a later
    # choice made by the user or another automation client.
    try {
        if ([int]$Office.AutomationSecurity -eq 3) { $Office.AutomationSecurity = $State.OldSecurity }
    } catch { $restored = $false }
    try {
        if ($Office.DisplayAlerts -eq $State.ForcedAlerts) { $Office.DisplayAlerts = $State.OldAlerts }
    } catch { $restored = $false }
    if ($State.Kind -eq 'word' -and $null -ne $State.OldUpdateLinks) {
        try {
            if ($Office.Options.UpdateLinksAtOpen -eq $false) { $Office.Options.UpdateLinksAtOpen = $State.OldUpdateLinks }
        } catch { $restored = $false }
    }
    if ($restored) {
        $State.SettingsActive = $false
        $State.SettingsRestored = $true
        Write-JTSNManifest $State
    }
    return $restored
}

function Invoke-JTSNOfficeCleanup {
    if ([string]::IsNullOrWhiteSpace($ManifestPath) -or -not (Test-Path -LiteralPath $ManifestPath)) { return }
    $state = Get-Content -LiteralPath $ManifestPath -Raw -Encoding UTF8 | ConvertFrom-Json
    if ($state.Complete -or $null -eq $state.Instance) { return }
    $process = Get-Process -Id $state.Instance.Pid -ErrorAction SilentlyContinue
    if ($null -eq $process) { return }
    # PID reuse must never let recovery touch an unrelated process.
    if ($process.StartTime.ToUniversalTime().Ticks.ToString() -ne $state.Instance.Started -or
        $process.ProcessName -ne $state.Instance.Name) { return }

    $expectedName = switch ($state.Kind) {
        'word' { 'WINWORD' }
        'powerpoint' { 'POWERPNT' }
        'excel' { 'EXCEL' }
        default { throw '알 수 없는 Office 정리 요청입니다.' }
    }
    if ($process.ProcessName -ne $expectedName) { throw 'Office 프로세스 종류가 일치하지 않습니다.' }

    if ($state.OwnedInstance -and $state.Kind -ne 'powerpoint') {
        # Only a process absent before our COM creation and positively mapped to
        # our application's window is owned. Never terminate an existing app.
        $process.Kill()
        [void]$process.WaitForExit(5000)
        if (-not $process.HasExited) { throw '변환용 Office 프로세스 정리를 완료하지 못했습니다.' }
        return
    }
    if ($state.Kind -ne 'powerpoint') {
        throw '기존 Office 인스턴스는 자동으로 종료하지 않았습니다.'
    }

    $shared = $null
    try {
        $shared = [Runtime.InteropServices.Marshal]::GetActiveObject('PowerPoint.Application')
        $identity = Get-JTSNProcessIdentity ([long]$shared.HWND)
        if ($identity.Pid -ne $state.Instance.Pid -or $identity.Started -ne $state.Instance.Started) {
            throw '기존 PowerPoint 인스턴스가 변경되어 자동 정리를 건너뛰었습니다.'
        }
        if (-not (Restore-JTSNOfficeSettings $shared $state)) {
            throw 'PowerPoint 설정을 복원하지 못했습니다. PowerPoint 창을 확인해 주세요.'
        }
        # A random tag belongs only to the untitled copy created for this
        # operation. Names, active documents, and the user's original are not used.
        for ($index = $shared.Presentations.Count; $index -ge 1; $index--) {
            $candidate = $null
            try {
                $candidate = $shared.Presentations.Item($index)
                if ($candidate.Tags.Item('JTSN_CONVERSION_ID') -eq $state.Operation) {
                    $candidate.Saved = -1
                    $candidate.Close()
                }
            } finally {
                if ($null -ne $candidate) { [void][Runtime.InteropServices.Marshal]::ReleaseComObject($candidate) }
            }
        }
        # Even a PowerPoint process we created can subsequently receive a user
        # presentation. Quit only after the tagged copy is gone and it is empty.
        if ($state.OwnedInstance -and $shared.Presentations.Count -eq 0) { $shared.Quit() }
    } finally {
        if ($null -ne $shared) { [void][Runtime.InteropServices.Marshal]::ReleaseComObject($shared) }
    }
}

if ($Cleanup) {
    try { Invoke-JTSNOfficeCleanup; exit 0 }
    catch { [Console]::Error.WriteLine($_.Exception.Message); exit 1 }
}
if ([string]::IsNullOrWhiteSpace($InputPath) -or [string]::IsNullOrWhiteSpace($OutputPath) -or
    [string]::IsNullOrWhiteSpace($Kind)) {
    [Console]::Error.WriteLine('입력 파일, 출력 파일 및 변환 종류가 필요합니다.')
    exit 1
}

$app = $null
$document = $null
$identityDocument = $null
$failure = $null
$cleanupSucceeded = $true
$progId = switch ($Kind) {
    'word' { 'Word.Application' }
    'powerpoint' { 'PowerPoint.Application' }
    'excel' { 'Excel.Application' }
}
$processName = switch ($Kind) {
    'word' { 'WINWORD' }
    'powerpoint' { 'POWERPNT' }
    'excel' { 'EXCEL' }
}
$existingProcessIds = @(Get-Process -Name $processName -ErrorAction SilentlyContinue | ForEach-Object { $_.Id })
$state = @{
    Kind = $Kind
    Operation = [Guid]::NewGuid().ToString('N')
    Instance = $null
    OwnedInstance = $false
    SettingsActive = $false
    SettingsRestored = $false
    OldSecurity = $null
    OldAlerts = $null
    OldUpdateLinks = $null
    ForcedAlerts = $(if ($Kind -eq 'powerpoint') { 1 } elseif ($Kind -eq 'excel') { $false } else { 0 })
    Complete = $false
}
try {
    Write-JTSNManifest $state
    if ($null -eq [type]::GetTypeFromProgID($progId)) {
        throw "Microsoft $($progId.Split('.')[0])가 설치되어 있지 않습니다. 해당 Office 앱을 설치한 PC에서 변환해 주세요."
    }
    # Word and Excel CreateObject produce a separate automation instance even
    # when a user already has the application open. PowerPoint may share one.
    $app = New-Object -ComObject $progId
    $state.OldSecurity = [int]$app.AutomationSecurity
    $state.OldAlerts = $app.DisplayAlerts
    if ($Kind -eq 'word') { $state.OldUpdateLinks = $app.Options.UpdateLinksAtOpen }
    # Record before changing settings, including the private identity document.
    $state.SettingsActive = $true
    Write-JTSNManifest $state
    $app.AutomationSecurity = 3
    $app.DisplayAlerts = $state.ForcedAlerts
    if ($Kind -eq 'word') { $app.Options.UpdateLinksAtOpen = $false }
    if ($Kind -eq 'word') {
        # Word exposes HWND on Window, not Application. This blank document is
        # created only in our new automation instance, and never saved.
        $identityDocument = $app.Documents.Add()
        $state.Instance = Get-JTSNProcessIdentity ([long]$identityDocument.ActiveWindow.Hwnd)
        $identityDocument.Close($false)
        [void][Runtime.InteropServices.Marshal]::FinalReleaseComObject($identityDocument)
        $identityDocument = $null
    } else {
        $state.Instance = Get-JTSNProcessIdentity ([long]$app.HWND)
    }
    $state.OwnedInstance = $existingProcessIds -notcontains $state.Instance.Pid
    Write-JTSNManifest $state
    try {
        switch ($Kind) {
            'word' {
                $app.Options.UpdateLinksAtOpen = $false
                $document = $app.Documents.Open($InputPath, $false, $true, $false, '', '', $false, '', '', 0, 0, $false, $false, 0, $true)
            }
            'powerpoint' {
                # Untitled=true creates a copy, even if the source is already
                # open in the user's PowerPoint instance.
                $document = $app.Presentations.Open($InputPath, -1, -1, 0)
                $document.Tags.Add('JTSN_CONVERSION_ID', $state.Operation)
            }
            'excel' {
                $document = $app.Workbooks.Open($InputPath, 0, $true, 5, '', '', $true)
            }
        }
    } finally {
        # Shared settings are needed only while opening the document. Restore
        # them before the potentially slow PDF export.
        if (-not (Restore-JTSNOfficeSettings $app $state)) {
            throw 'Office 설정을 복원하지 못했습니다.'
        }
    }
    switch ($Kind) {
        'word' { $document.ExportAsFixedFormat($OutputPath, 17, $false) }
        'powerpoint' { $document.SaveAs($OutputPath, 32) }
        'excel' { $document.ExportAsFixedFormat(0, $OutputPath) }
    }
    if (-not (Test-Path -LiteralPath $OutputPath -PathType Leaf)) {
        throw 'PDF 결과 파일이 생성되지 않았습니다.'
    }
} catch {
    $failure = $_.Exception.Message
} finally {
    if ($null -ne $identityDocument) {
        try { $identityDocument.Close($false) } catch { $cleanupSucceeded = $false }
        try { [void][Runtime.InteropServices.Marshal]::FinalReleaseComObject($identityDocument) } catch {}
    }
    if ($null -ne $document) {
        try {
            if ($Kind -eq 'powerpoint') {
                $document.Saved = -1
                $document.Close()
            } else {
                $document.Close($false)
            }
        } catch {
            $cleanupSucceeded = $false
            if ($null -eq $failure) { $failure = '변환한 Office 문서를 닫지 못했습니다.' }
        }
        try { [void][Runtime.InteropServices.Marshal]::FinalReleaseComObject($document) } catch {}
    }
    if ($null -ne $app) {
        try {
            if (-not (Restore-JTSNOfficeSettings $app $state)) {
                $cleanupSucceeded = $false
                if ($null -eq $failure) { $failure = 'Office 설정을 복원하지 못했습니다.' }
            }
        } catch {
            $cleanupSucceeded = $false
            if ($null -eq $failure) { $failure = $_.Exception.Message }
        }
        try {
            $openCount = switch ($Kind) {
                'word' { $app.Documents.Count }
                'powerpoint' { $app.Presentations.Count }
                'excel' { $app.Workbooks.Count }
            }
            if ($state.OwnedInstance -and $openCount -eq 0) { $app.Quit() }
            if ($openCount -gt 0) {
                # Do not let later recovery terminate an app now containing
                # other documents (for example one opened by the user).
                $state.OwnedInstance = $false
            }
        } catch {
            $cleanupSucceeded = $false
            if ($null -eq $failure) { $failure = '변환용 Office 앱을 정리하지 못했습니다.' }
        }
        try { [void][Runtime.InteropServices.Marshal]::FinalReleaseComObject($app) } catch {}
    }
    $state.Complete = $cleanupSucceeded
    Write-JTSNManifest $state
    [GC]::Collect()
    [GC]::WaitForPendingFinalizers()
}
if ($null -ne $failure) {
    [Console]::Error.WriteLine($failure)
    exit 1
}
exit 0
