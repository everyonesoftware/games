#Requires -Version 7.2
<# Run only in an unlocked, disposable hosted Windows account. The workflow must
   impose a five-minute step timeout and retain EvidenceDirectory on failure. #>
[CmdletBinding()]
param(
    [Parameter(Mandatory)][string]$InstallerPath,
    [Parameter(Mandatory)][string]$EvidenceDirectory
)
Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'
$evidence = $ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($EvidenceDirectory)
if ((Test-Path -LiteralPath $evidence) -and @(Get-ChildItem -LiteralPath $evidence -Force).Count) {
    throw 'EvidenceDirectory must be new or empty'
}
$null = [IO.Directory]::CreateDirectory($evidence)
$summary = [ordered]@{ status = 'failed'; phase = 'preflight'; installer = $InstallerPath; sha256 = $null;
    installRoot = $null; version = $null; source = $null; screenshotSha256 = $null; failure = $null; cleanupError = $null }
$app = $null
$updateExe = $null
$started = Get-Date

function Save-Evidence($Value, [string]$Name) {
    ConvertTo-Json -InputObject $Value -Depth 6 | Set-Content -LiteralPath (Join-Path $evidence $Name) -Encoding utf8
}

function Invoke-InstallerProcess([string]$Path, [string[]]$Arguments, [string]$Label, [int]$Seconds) {
    $info = [Diagnostics.ProcessStartInfo]::new($Path)
    $info.UseShellExecute = $false
    $info.WorkingDirectory = $evidence
    foreach ($item in $Arguments) { $info.ArgumentList.Add($item) }
    $process = [Diagnostics.Process]::Start($info)
    try {
        if (-not $process.WaitForExit(1000 * $Seconds)) {
            if (-not $process.HasExited) { $process.Kill($true); $null = $process.WaitForExit(5000) }
            throw "$Label timed out after ${Seconds}s"
        }
        Save-Evidence @{ executable = $Path; arguments = $Arguments; exitCode = $process.ExitCode } "$Label.json"
        if ($process.ExitCode -ne 0) { throw "$Label exited with code $($process.ExitCode)" }
    } finally { $process.Dispose() }
}

function Get-GamesRegistration {
    foreach ($hive in @('CurrentUser', 'LocalMachine')) {
        foreach ($view in @('Registry32', 'Registry64')) {
            $base = [Microsoft.Win32.RegistryKey]::OpenBaseKey($hive, $view)
            try {
                $key = $base.OpenSubKey('Software\Microsoft\Windows\CurrentVersion\Uninstall\Games')
                if ($key) {
                    try { [pscustomobject]@{ hive = $hive; location = $key.GetValue('InstallLocation'); version = $key.GetValue('DisplayVersion') } }
                    finally { $key.Dispose() }
                }
            } finally { $base.Dispose() }
        }
    }
}

function Get-GamesShortcuts {
    $roots = foreach ($folder in @('StartMenu', 'CommonStartMenu', 'DesktopDirectory', 'CommonDesktopDirectory')) {
        [Environment]::GetFolderPath($folder)
    }
    $shell = New-Object -ComObject WScript.Shell
    try {
        foreach ($root in $roots | Select-Object -Unique) {
            if (-not $root -or -not (Test-Path -LiteralPath $root)) { continue }
            foreach ($file in Get-ChildItem -LiteralPath $root -Filter 'Games.lnk' -Recurse -File -Force) {
                $link = $shell.CreateShortcut($file.FullName)
                try { [pscustomobject]@{ path = $file.FullName; target = $link.TargetPath } }
                finally { $null = [Runtime.InteropServices.Marshal]::FinalReleaseComObject($link) }
            }
        }
    } finally { $null = [Runtime.InteropServices.Marshal]::FinalReleaseComObject($shell) }
}

try {
    if (-not $IsWindows -or [Runtime.InteropServices.RuntimeInformation]::ProcessArchitecture -ne 'X64' -or
        [Runtime.InteropServices.RuntimeInformation]::OSArchitecture -ne 'X64' -or -not [Environment]::UserInteractive -or
        (Get-Process -Id $PID).SessionId -eq 0) { throw 'Native x64 interactive Windows is required for installer smoke' }

    . "$PSScriptRoot/release-validation.ps1"
    $installer = Get-Item -LiteralPath $InstallerPath
    if ($installer.PSIsContainer -or $installer.Name -cnotmatch '\AGames-Windows-(0\.1\.(?:0|[1-9][0-9]*))\.exe\z') {
        throw 'InstallerPath must name the staged Games-Windows-0.1.N.exe'
    }
    $version = $Matches[1]
    $summary.version = $version
    $summary.installer = $installer.FullName
    $summary.sha256 = (Get-FileHash -LiteralPath $installer.FullName).Hash.ToLowerInvariant()
    $manifest = Get-Content -LiteralPath (Join-Path $installer.DirectoryName 'windows.json') -Raw | ConvertFrom-Json -AsHashtable
    $record = @($manifest.files | Where-Object { $_.name -ceq $installer.Name })
    $sidecar = (Get-Content -LiteralPath ($installer.FullName + '.sha256') -Raw).TrimEnd("`r", "`n")
    if ($manifest.platform -cne 'windows' -or $manifest.version -cne $version -or $manifest.source -cnotmatch '\A[0-9a-f]{40}\z' -or
        $record.Count -ne 1 -or $record[0].size -ne $installer.Length -or $record[0].sha256 -cne $summary.sha256 -or
        $sidecar -cne "$($summary.sha256)  $($installer.Name)" -or (Get-GamesPeMachine $installer.FullName) -notin @(0x14c, 0x8664)) {
        throw 'Installer does not match its staged manifest/checksum'
    }
    $summary.source = $manifest.source
    if (@(Get-GamesRegistration).Count -or @(Get-GamesShortcuts).Count -or (Get-Process -Name Games -ErrorAction SilentlyContinue) -or
        (Test-Path -LiteralPath (Join-Path $env:LOCALAPPDATA 'Games'))) {
        throw 'Existing Games state; use a disposable Windows account'
    }

    Add-Type -AssemblyName System.Windows.Forms, System.Drawing
    Add-Type -TypeDefinition @'
using System;
using System.Runtime.InteropServices;
namespace GamesSmoke {
    public static class Desktop {
        [StructLayout(LayoutKind.Sequential)] public struct Rect { public int Left, Top, Right, Bottom; }
        [DllImport("user32.dll")] public static extern IntPtr OpenInputDesktop(uint flags, bool inherit, uint access);
        [DllImport("user32.dll")] public static extern bool SwitchDesktop(IntPtr desktop);
        [DllImport("user32.dll")] public static extern bool CloseDesktop(IntPtr desktop);
        [DllImport("user32.dll")] public static extern IntPtr SetThreadDpiAwarenessContext(IntPtr context);
        [DllImport("user32.dll")] public static extern uint GetWindowThreadProcessId(IntPtr hwnd, out uint pid);
        [DllImport("user32.dll")] public static extern bool IsWindowVisible(IntPtr hwnd);
        [DllImport("user32.dll")] public static extern bool ShowWindow(IntPtr hwnd, int command);
        [DllImport("user32.dll")] public static extern bool SetForegroundWindow(IntPtr hwnd);
        [DllImport("user32.dll")] public static extern IntPtr GetForegroundWindow();
        [DllImport("user32.dll")] private static extern IntPtr SendMessageTimeout(IntPtr hwnd, uint msg,
            UIntPtr wParam, IntPtr lParam, uint flags, uint timeout, out UIntPtr result);
        [DllImport("dwmapi.dll")] private static extern int DwmGetWindowAttribute(IntPtr hwnd, int attribute, out Rect rect, int size);
        public static bool Ready(IntPtr hwnd, uint expectedPid, out Rect rect) {
            rect = default;
            return hwnd != IntPtr.Zero && GetWindowThreadProcessId(hwnd, out uint pid) != 0 && pid == expectedPid &&
                IsWindowVisible(hwnd) && SendMessageTimeout(hwnd, 0, UIntPtr.Zero, IntPtr.Zero, 2, 1000, out _) != IntPtr.Zero &&
                DwmGetWindowAttribute(hwnd, 9, out rect, Marshal.SizeOf<Rect>()) == 0 &&
                rect.Right - rect.Left >= 100 && rect.Bottom - rect.Top >= 100;
        }
    }
}
'@
    $desktop = [GamesSmoke.Desktop]::OpenInputDesktop(0, $false, 0x0100)
    if ($desktop -eq [IntPtr]::Zero) { throw 'Could not open the interactive input desktop' }
    try { if (-not [GamesSmoke.Desktop]::SwitchDesktop($desktop)) { throw 'Input desktop is locked or unavailable' } }
    finally { $null = [GamesSmoke.Desktop]::CloseDesktop($desktop) }
    Save-Evidence @{ os = [Environment]::OSVersion.VersionString; sessionId = (Get-Process -Id $PID).SessionId; image = $env:ImageOS } 'environment.json'

    $root = Join-Path ([IO.Path]::GetTempPath()) ('Games-smoke-' + [guid]::NewGuid().ToString('N'))
    $summary.installRoot = $root
    $summary.phase = 'install'
    $appExe = Join-Path $root 'current/Games.exe'
    $updateExe = Join-Path $root 'Update.exe' # also used to attempt cleanup after a partial install
    # Pinned Setup's silent mode suppresses first launch. Do not install to the default or reuse a profile.
    Invoke-InstallerProcess $installer.FullName @('--silent', '--installto', $root, '--log', (Join-Path $evidence 'install.log')) 'install' 85
    if ((Get-GamesPeMachine $appExe) -ne 0x8664 -or (Get-GamesPeMachine $updateExe) -notin @(0x14c, 0x8664)) {
        throw 'Unexpected installed PE architecture'
    }
    Test-GamesPublish -Directory (Join-Path $root 'current') -Version $version -Source $manifest.source
    $registrations = @(Get-GamesRegistration)
    $links = @(Get-GamesShortcuts)
    Save-Evidence @{ registration = $registrations; shortcuts = $links } 'installed.json'
    if (-not $registrations.Count -or @($registrations | Where-Object {
        $_.hive -ne 'CurrentUser' -or -not $_.location -or $_.location.TrimEnd('\') -ine $root -or $_.version -cne $version
    }).Count) { throw 'Games install registration does not match the isolated root and version' }
    if (-not @($links | Where-Object { $_.target.StartsWith($root + '\', [StringComparison]::OrdinalIgnoreCase) }).Count) {
        throw 'No Games shortcut targets the isolated installation'
    }

    $summary.phase = 'launch'
    $oldServer = $env:GAMES_SERVER_URL
    try {
        Remove-Item Env:GAMES_SERVER_URL -ErrorAction SilentlyContinue
        $app = Start-Process -FilePath $appExe -WorkingDirectory (Split-Path $appExe) -PassThru `
            -RedirectStandardOutput (Join-Path $evidence 'app-stdout.txt') -RedirectStandardError (Join-Path $evidence 'app-stderr.txt')
    } finally { $env:GAMES_SERVER_URL = $oldServer }
    $deadline = [Diagnostics.Stopwatch]::StartNew()
    $samples = 0
    $lastHandle = [IntPtr]::Zero
    $window = [IntPtr]::Zero
    $rect = [GamesSmoke.Desktop+Rect]::new()
    while ($deadline.Elapsed.TotalSeconds -lt 45) {
        $app.Refresh()
        if ($app.HasExited) { throw "Installed Games exited before window acceptance: $($app.ExitCode)" }
        $window = $app.MainWindowHandle
        if ($app.MainWindowTitle -ceq 'Games' -and [GamesSmoke.Desktop]::Ready($window, $app.Id, [ref]$rect)) {
            if ($window -eq $lastHandle) { $samples++ } else { $samples = 1 }
            if ($samples -ge 3) { break }
        } else { $samples = 0 }
        $lastHandle = $window
        Start-Sleep -Milliseconds 750
    }
    if ($samples -lt 3) { throw 'Did not find a stable, responsive, visible Games window' }

    $summary.phase = 'screenshot'
    $dpi = [GamesSmoke.Desktop]::SetThreadDpiAwarenessContext([IntPtr]::new(-4))
    if ($dpi -eq [IntPtr]::Zero) { throw 'Could not set physical-pixel DPI context for screenshot' }
    try {
        $null = [GamesSmoke.Desktop]::ShowWindow($window, 3)
        $null = [GamesSmoke.Desktop]::SetForegroundWindow($window)
        Start-Sleep -Milliseconds 750
        if ([GamesSmoke.Desktop]::GetForegroundWindow() -ne $window -or -not [GamesSmoke.Desktop]::Ready($window, $app.Id, [ref]$rect)) {
            throw 'Games is not a responsive foreground window for capture'
        }
        $width = $rect.Right - $rect.Left; $height = $rect.Bottom - $rect.Top
        $screen = [Windows.Forms.SystemInformation]::VirtualScreen
        if ($rect.Left -lt $screen.Left -or $rect.Top -lt $screen.Top -or $rect.Right -gt $screen.Right -or $rect.Bottom -gt $screen.Bottom) {
            throw 'Games screenshot bounds are offscreen'
        }
        $bitmap = [Drawing.Bitmap]::new($width, $height)
        try {
            $graphics = [Drawing.Graphics]::FromImage($bitmap)
            try { $graphics.CopyFromScreen($rect.Left, $rect.Top, 0, 0, $bitmap.Size) } finally { $graphics.Dispose() }
            $screenshot = Join-Path $evidence 'window.png'
            $bitmap.Save($screenshot, [Drawing.Imaging.ImageFormat]::Png)
            $colors = [Collections.Generic.HashSet[int]]::new()
            for ($x = 0; $x -lt $width; $x += 11) {
                for ($y = 0; $y -lt $height; $y += 11) { $null = $colors.Add($bitmap.GetPixel($x, $y).ToArgb()) }
            }
            if ($colors.Count -lt 8 -or [GamesSmoke.Desktop]::GetForegroundWindow() -ne $window -or
                -not [GamesSmoke.Desktop]::Ready($window, $app.Id, [ref]$rect)) { throw 'Capture was blank or Games stopped being a responsive foreground window' }
            $summary.screenshotSha256 = (Get-FileHash -LiteralPath $screenshot).Hash.ToLowerInvariant()
            Save-Evidence @{ pid = $app.Id; hwnd = $window.ToInt64(); width = $width; height = $height; sampledColors = $colors.Count } 'window.json'
        } finally { $bitmap.Dispose() }
    } finally { $null = [GamesSmoke.Desktop]::SetThreadDpiAwarenessContext($dpi) }

    $summary.phase = 'close'
    if (-not $app.CloseMainWindow() -or -not $app.WaitForExit(15000) -or $app.ExitCode -ne 0) { throw 'Games did not close gracefully' }
    $summary.phase = 'uninstall'
    Invoke-InstallerProcess $updateExe @('--uninstall', '--silent', '--log', (Join-Path $evidence 'uninstall.log')) 'uninstall' 40
    $deadline.Restart()
    do {
        # The updater asynchronously self-deletes. Do not delete files or registry entries to pass.
        $remaining = [ordered]@{ registrations = @(Get-GamesRegistration); shortcuts = @(Get-GamesShortcuts); files = @() }
        if (Test-Path -LiteralPath $root) { $remaining.files = @(Get-ChildItem -LiteralPath $root -Recurse -File -Force | Select-Object -ExpandProperty FullName) }
        if (-not ($remaining.registrations.Count -or $remaining.shortcuts.Count -or $remaining.files.Count)) { break }
        Start-Sleep -Milliseconds 500
    } while ($deadline.Elapsed.TotalSeconds -lt 30)
    Save-Evidence $remaining 'remaining.json'
    if ($remaining.registrations.Count -or $remaining.shortcuts.Count -or $remaining.files.Count) { throw 'Uninstall left Games payload, registration, or shortcuts' }
    $summary.phase = 'complete'
    $summary.status = 'passed'
} catch {
    $summary.failure = $_.ToString()
    ($_ | Format-List * -Force | Out-String) | Set-Content -LiteralPath (Join-Path $evidence 'failure.txt')
} finally {
    if ($summary.status -eq 'failed' -and $app -and $app.HasExited) { Save-Evidence @{ pid = $app.Id; exitCode = $app.ExitCode } 'app-exit.json' }
    if ($app) {
        try { if (-not $app.HasExited) { $app.Kill($true); $null = $app.WaitForExit(5000) } }
        catch { $summary.cleanupError = $_.ToString() }
        finally { $app.Dispose() }
    }
    if ($summary.status -eq 'failed' -and $updateExe -and (Test-Path -LiteralPath $updateExe -PathType Leaf)) {
        try { Invoke-InstallerProcess $updateExe @('--uninstall', '--silent', '--log', (Join-Path $evidence 'cleanup.log')) 'cleanup' 15 }
        catch { $summary.cleanupError = "$($summary.cleanupError) $_" }
    }
    Save-Evidence $summary 'summary.json'
    if ($IsWindows -and $summary.phase -in @('launch', 'screenshot', 'close')) {
        try {
            $events = @(Get-WinEvent -FilterHashtable @{ LogName = 'Application'; StartTime = $started;
                ProviderName = @('Application Error', '.NET Runtime', 'Windows Error Reporting') } -MaxEvents 40 |
                Select-Object TimeCreated, Id, ProviderName, Message)
            Save-Evidence $events 'app-events.json'
        } catch { $_.ToString() | Set-Content -LiteralPath (Join-Path $evidence 'events-unavailable.txt') }
    }
}
if ($summary.status -ne 'passed') { Write-Error "Games installer smoke failed in $($summary.phase): $($summary.failure)" -ErrorAction Continue; exit 1 }
Write-Host "Games native install, visible launch, capture and uninstall passed: $evidence"
