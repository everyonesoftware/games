#Requires -Version 7.2
[CmdletBinding()]
param([Parameter(Mandatory)][string]$VpkPath)
Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'
$root = Join-Path ([IO.Path]::GetTempPath()) ('games-packaging-checks-' + [guid]::NewGuid().ToString('N'))
try {
    # This is a naming/integrity probe, not native WinUI publish or installer acceptance.
    $null = New-Item -ItemType Directory -Path "$root/input/nested"
    $output = "$root/packed"
    # The actual pinned Windows launcher is sufficient as a scratch PE; never execute it.
    $exe = Join-Path $root 'input/Games.exe'
    if (-not $env:GAMES_TEST_X64_PE) { throw 'Set GAMES_TEST_X64_PE to a disposable x64 Windows PE fixture' }
    Copy-Item -LiteralPath $env:GAMES_TEST_X64_PE -Destination $exe
    Set-Content -LiteralPath "$root/input/nested/runtime.dat" 'nested publish dependency'
    . "$PSScriptRoot/../release-validation.ps1"
    # Supply placeholders for presence validation only; missing branding must fail before PE validation.
    $presence = "$root/presence"
    $null = New-Item -ItemType Directory -Path "$presence/Assets"
    foreach ($name in @('Games.exe', 'Games.dll', 'Games.Core.dll', 'Games.deps.json', 'Games.runtimeconfig.json',
        'Velopack.dll', 'resources.pri', 'Microsoft.UI.Xaml.dll', 'Microsoft.WindowsAppRuntime.dll', 'coreclr.dll', 'hostfxr.dll', 'hostpolicy.dll',
        'Assets/Games.ico', 'Assets/Games.png')) {
        Set-Content -LiteralPath "$presence/$name" 'presence fixture'
    }
    foreach ($name in @('Assets/Games.ico', 'Assets/Games.png')) {
        foreach ($content in @($null, '')) {
            if ($null -eq $content) { Remove-Item -LiteralPath "$presence/$name" }
            else { [IO.File]::WriteAllText("$presence/$name", $content) }
            $rejected = $false
            try { Test-GamesPublish -Directory $presence -Version '0.1.123' -Source ('0' * 40) }
            catch {
                if ($_.Exception.Message -cne "Missing/empty native publish file: $name") { throw }
                $rejected = $true
            }
            if (-not $rejected) { throw "Native publish accepted missing/empty $name" }
        }
        Set-Content -LiteralPath "$presence/$name" 'presence fixture'
    }
    $null = New-Item -ItemType Directory -Path "$root/input/Assets"
    foreach ($name in @('Games.ico', 'Games.png')) {
        Copy-Item -LiteralPath "$PSScriptRoot/../Games.App/Assets/$name" -Destination "$root/input/Assets/$name"
    }
    Invoke-GamesPack -VpkPath $VpkPath -PublishDirectory "$root/input" -Directory $output -Version '0.1.123'
    $assets = @(Test-GamesPack -Directory $output -PublishDirectory "$root/input" -Version '0.1.123')
    if (($assets -join ',') -cne 'Games-win-x64-Setup.exe,releases.win-x64.json,Games-0.1.123-win-x64-full.nupkg') {
        throw "Unexpected stageable assets: $assets"
    }

    function Assert-Rejected([string]$Reason) {
        try { $null = Test-GamesPack -Directory $output -PublishDirectory "$root/input" -Version '0.1.123' }
        catch { if ($_.Exception.Message -like "*$Reason*") { return }; throw }
        throw "Invalid fixture accepted: expected $Reason"
    }
    $feedPath = Join-Path $output 'releases.win-x64.json'
    $feed = Get-Content -LiteralPath $feedPath -Raw
    Set-Content -LiteralPath $feedPath ($feed.Replace('-win-x64-full.nupkg', '-full.nupkg'))
    Assert-Rejected 'feed identity'
    $digest = (Get-FileHash -LiteralPath (Join-Path $output $assets[2])).Hash
    Set-Content -LiteralPath $feedPath ($feed.Replace($digest, ('0' * 64)))
    Assert-Rejected 'SHA256'
    Set-Content -LiteralPath $feedPath $feed
    $setupPath = Join-Path $output $assets[0]
    $stream = [IO.File]::Open($setupPath, [IO.FileMode]::Open, [IO.FileAccess]::ReadWrite)
    try {
        $stream.Position = $stream.Length - 1
        $original = $stream.ReadByte()
        $stream.Position--
        $stream.WriteByte($original -bxor 1)
    } finally { $stream.Dispose() }
    Assert-Rejected 'embedded Setup package'
    $stream = [IO.File]::OpenWrite($setupPath)
    try {
        $stream.Position = $stream.Length - 1
        $stream.WriteByte($original)
    } finally { $stream.Dispose() }
    foreach ($name in @('Games.ico', 'Games.png')) {
        $file = "$root/input/Assets/$name"
        $original = [IO.File]::ReadAllBytes($file)
        $modified = [byte[]]($original.Clone())
        $modified[-1] = $modified[-1] -bxor 1
        [IO.File]::WriteAllBytes($file, $modified)
        try { Assert-Rejected 'installer artwork differs' }
        finally { [IO.File]::WriteAllBytes($file, $original) }
    }
    Add-Content -LiteralPath "$root/input/nested/runtime.dat" 'changed publish bytes'
    Assert-Rejected 'payload differs'
    Remove-Item -LiteralPath "$root/input/nested/runtime.dat"
    Assert-Rejected 'unexpected payload'
    if (-not $IsWindows) {
        $pwsh = (Get-Process -Id $PID).Path
        $evidence = "$root/smoke-evidence"
        & $pwsh -NoProfile -File "$PSScriptRoot/../test-installer.ps1" -InstallerPath "$output/$($assets[0])" -EvidenceDirectory $evidence
        if ($LASTEXITCODE -ne 1 -or -not (Test-Path -LiteralPath "$evidence/summary.json")) {
            throw 'Non-Windows smoke must fail closed and retain evidence'
        }
        $summary = Get-Content -LiteralPath "$evidence/summary.json" -Raw | ConvertFrom-Json
        if ($summary.status -cne 'failed' -or $summary.failure -notlike '*interactive Windows*') {
            throw 'Unexpected non-Windows smoke verdict'
        }
    }
    Write-Host 'Real Velopack naming and positive/negative package validation checks passed.'
} finally {
    if (Test-Path -LiteralPath $root) { Remove-Item -LiteralPath $root -Recurse -Force }
}
