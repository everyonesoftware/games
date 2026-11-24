#Requires -Version 7.2
[CmdletBinding()]
param(
    [Parameter(Mandatory)][ValidatePattern('\A0\.1\.(0|[1-9][0-9]*)\z')][string]$Version,
    [Parameter(Mandatory)][ValidateScript({ $_ -cmatch '\A[0-9a-f]{40}\z' })][string]$Source,
    [Parameter(Mandatory)][string]$OutputDirectory,
    [string]$Feed = ''
)
Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'
$PSNativeCommandUseErrorActionPreference = $false

if (-not $IsWindows -or [Runtime.InteropServices.RuntimeInformation]::ProcessArchitecture -ne 'X64' -or
    [Runtime.InteropServices.RuntimeInformation]::OSArchitecture -ne 'X64') { throw 'Native x64 Windows is required to stage Games' }
if (-not [IO.Path]::IsPathFullyQualified($OutputDirectory)) { throw 'OutputDirectory must be an absolute path' }
if ($Feed -and ($Feed -match '[;\s"`]' -or -not [Uri]::IsWellFormedUriString($Feed, [UriKind]::Absolute) -or
    ([Uri]$Feed).Scheme -cne 'https' -or ([Uri]$Feed).UserInfo -or $Feed -match '[?#]' -or -not $Feed.EndsWith('/'))) {
    throw 'Feed must be an absolute HTTPS directory URL ending in /, without credentials, query, or fragment'
}
. "$PSScriptRoot/release-validation.ps1"

$project = Join-Path $PSScriptRoot 'Games.App/Games.App.csproj'
function Confirm-GamesSource {
    $head = git -C $PSScriptRoot rev-parse --verify HEAD
    if ($LASTEXITCODE -ne 0 -or $head -cne $Source) { throw 'Source must be the exact checked-out Git HEAD' }
    $changes = @(git -C $PSScriptRoot status --porcelain --untracked-files=all -- Games.App Games.Core)
    if ($LASTEXITCODE -ne 0 -or $changes.Count) { throw 'Native application inputs must match checked-out source' }
}
Confirm-GamesSource

$output = [IO.Path]::TrimEndingDirectorySeparator([IO.Path]::GetFullPath($OutputDirectory))
if (Test-Path -LiteralPath $output) {
    $existing = Get-Item -LiteralPath $output -Force
    if (-not $existing.PSIsContainer -or ($existing.Attributes -band [IO.FileAttributes]::ReparsePoint) -or
        @(Get-ChildItem -LiteralPath $output -Force).Count) { throw 'OutputDirectory must be new or empty; refusing to overwrite an existing stage' }
}
$parent = [IO.Path]::GetDirectoryName($output)
if (-not $parent) { throw 'Cannot stage to a filesystem root' }
$null = [IO.Directory]::CreateDirectory($parent)
$work = Join-Path $parent ('.games-stage-' + [guid]::NewGuid().ToString('N'))
$null = [IO.Directory]::CreateDirectory($work)
try {
    $publish = Join-Path $work 'publish'
    $packed = Join-Path $work 'packed'
    $tools = Join-Path $work 'tools'
    $stage = Join-Path $work 'stage'
    $null = [IO.Directory]::CreateDirectory($stage)

    # Keep the app's native PRI/WinUI defaults. Explicitly override any ambient feed with the supplied value (empty by default).
    & dotnet publish $project --configuration Release --runtime win-x64 --self-contained true --output $publish `
        "-p:Version=$Version" "-p:InformationalVersion=$Version+$Source" '-p:IncludeSourceRevisionInInformationalVersion=false' "-p:GamesWindowsFeed=$Feed"
    if ($LASTEXITCODE -ne 0) { throw "Native dotnet publish failed: $LASTEXITCODE" }
    Test-GamesPublish -Directory $publish -Version $Version -Source $Source

    & dotnet tool install vpk --tool-path $tools --version 1.2.161
    if ($LASTEXITCODE -ne 0) { throw "Pinned vpk installation failed: $LASTEXITCODE" }
    Invoke-GamesPack -VpkPath (Join-Path $tools 'vpk.exe') -PublishDirectory $publish -Directory $packed -Version $Version
    $setup, $feedName, $package = Test-GamesPack -Directory $packed -PublishDirectory $publish -Version $Version

    # Only setup is renamed for release attachment. The feed and its referenced filename and bytes are unchanged.
    $installer = "Games-Windows-$Version.exe"
    Copy-Item -LiteralPath (Join-Path $packed $setup) -Destination (Join-Path $stage $installer)
    foreach ($name in @($feedName, $package)) { Copy-Item -LiteralPath (Join-Path $packed $name) -Destination $stage }
    $checksum = "$installer.sha256"
    $installerHash = (Get-FileHash -LiteralPath (Join-Path $stage $installer)).Hash.ToLowerInvariant()
    "$installerHash  $installer" | Set-Content -LiteralPath (Join-Path $stage $checksum) -Encoding ascii
    $files = foreach ($name in @($installer, $checksum, $feedName, $package)) {
        $file = Get-Item -LiteralPath (Join-Path $stage $name)
        [ordered]@{ name = $name; sha256 = (Get-FileHash -LiteralPath $file.FullName).Hash.ToLowerInvariant(); size = $file.Length }
    }
    [ordered]@{ platform = 'windows'; version = $Version; source = $Source; files = @($files) } |
        ConvertTo-Json -Depth 5 | Set-Content -LiteralPath (Join-Path $stage 'windows.json') -Encoding utf8

    Confirm-GamesSource
    if (Test-Path -LiteralPath $output) { [IO.Directory]::Delete($output, $false) }
    [IO.Directory]::Move($stage, $output)
    Write-Host "Staged unsigned Games Windows $Version ($Source) to $output"
} finally {
    Remove-Item -LiteralPath $work -Recurse -Force
}
