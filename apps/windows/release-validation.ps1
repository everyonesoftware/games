# Dot-sourced by staging and by the actual pinned-vpk packaging probe.
function Invoke-GamesPack([string]$VpkPath, [string]$PublishDirectory, [string]$Directory, [string]$Version) {
    $mode = @(); if (-not $IsWindows) { $mode = @('[win]') }
    & $VpkPath @mode pack --packId Games --packTitle Games --packAuthors 'Everyone Software' --packVersion $Version `
        --packDir $PublishDirectory --mainExe Games.exe --runtime win-x64 --channel win-x64 --framework vcredist143-x64 `
        --icon (Join-Path $PublishDirectory 'Assets/Games.ico') --splashImage (Join-Path $PublishDirectory 'Assets/Games.png') `
        --noPortable --delta None --noDefaultExclude --exclude '(?!)' --shortcuts StartMenuRoot --outputDir $Directory --yes --skip-updates
    if ($LASTEXITCODE -ne 0) { throw "Pinned vpk pack failed: $LASTEXITCODE" }
}
function Get-GamesPeMachine([string]$Path) {
    $reader = [IO.BinaryReader]::new([IO.File]::OpenRead($Path))
    try {
        if ($reader.ReadUInt16() -ne 0x5a4d) { throw "Not a Windows PE: $Path" }
        $reader.BaseStream.Position = 0x3c
        $reader.BaseStream.Position = $reader.ReadUInt32()
        if ($reader.ReadUInt32() -ne 0x4550) { throw "Not a Windows PE: $Path" }
        $reader.ReadUInt16()
    } finally { $reader.Dispose() }
}

function Get-GamesPublishFiles([string]$Directory) {
    $files = [Collections.Generic.Dictionary[string,IO.FileInfo]]::new([StringComparer]::OrdinalIgnoreCase)
    foreach ($item in Get-ChildItem -LiteralPath $Directory -Recurse -Force) {
        if ($item.Attributes -band [IO.FileAttributes]::ReparsePoint) { throw "Unexpected link in publish output: $item" }
        if (-not $item.PSIsContainer) {
            $path = [IO.Path]::GetRelativePath($Directory, $item.FullName).Replace([IO.Path]::DirectorySeparatorChar, '/')
            $files.Add($path, $item)
        }
    }
    return ,$files
}

function Test-GamesPublish([string]$Directory, [string]$Version, [string]$Source) {
    $files = Get-GamesPublishFiles $Directory
    foreach ($name in @('Games.exe', 'Games.dll', 'Games.Core.dll', 'Games.deps.json', 'Games.runtimeconfig.json',
        'Velopack.dll', 'resources.pri', 'Microsoft.UI.Xaml.dll', 'Microsoft.WindowsAppRuntime.dll', 'coreclr.dll', 'hostfxr.dll', 'hostpolicy.dll',
        'Assets/Games.ico', 'Assets/Games.png')) {
        if (-not $files.ContainsKey($name) -or $files[$name].Length -eq 0) { throw "Missing/empty native publish file: $name" }
    }
    foreach ($name in @('Games.exe', 'Microsoft.UI.Xaml.dll', 'Microsoft.WindowsAppRuntime.dll', 'coreclr.dll', 'hostfxr.dll', 'hostpolicy.dll')) {
        if ((Get-GamesPeMachine $files[$name].FullName) -ne 0x8664) { throw "Not a native x64 PE: $name" }
    }
    $options = (Get-Content -LiteralPath $files['Games.runtimeconfig.json'].FullName -Raw | ConvertFrom-Json -AsHashtable).runtimeOptions
    $target = (Get-Content -LiteralPath $files['Games.deps.json'].FullName -Raw | ConvertFrom-Json -AsHashtable).runtimeTarget.name
    if ($options.Contains('framework') -or $options.Contains('frameworks') -or -not $options['includedFrameworks'] -or $target -cnotlike '*/win-x64') {
        throw 'Expected a self-contained win-x64 .NET runtime'
    }
    $metadata = [Diagnostics.FileVersionInfo]::GetVersionInfo($files['Games.dll'].FullName)
    if ($metadata.ProductVersion -cne "$Version+$Source") { throw "Unexpected Games.dll ProductVersion: $($metadata.ProductVersion)" }
}

function Test-GamesSetupBundle([string]$Path, [long]$PackageSize, [string]$PackageHash) {
    # Velopack 1.2.161 setup.rs stores two little-endian Int64s immediately before this marker.
    $encoding = [Text.Encoding]::Latin1
    $marker = $encoding.GetString([Convert]::FromHexString('94f0b17b6893e02937eb34ef53aae7d42b54f5707ef5d6f57854983e5e94ed7d'))
    $reader = [IO.BinaryReader]::new([IO.File]::OpenRead($Path))
    try {
        $offset = $reader.BaseStream.Length - $PackageSize
        if ($offset -lt 48 -or $offset -gt 32MB) { throw 'Unexpected embedded Setup package offset' }
        $stub = $reader.ReadBytes([int]$offset)
        $signatureIndex = $encoding.GetString($stub).IndexOf($marker, [StringComparison]::Ordinal)
        if ($signatureIndex -lt 16 -or [BitConverter]::ToInt64($stub, $signatureIndex - 16) -ne $offset -or
            [BitConverter]::ToInt64($stub, $signatureIndex - 8) -ne $PackageSize -or
            (Get-FileHash -InputStream $reader.BaseStream).Hash -ine $PackageHash) { throw 'Invalid embedded Setup package: expected the exact feed package bytes' }
    } finally { $reader.Dispose() }
}

function Test-GamesPack([string]$Directory, [string]$PublishDirectory, [string]$Version) {
    $setup = 'Games-win-x64-Setup.exe'
    $feed = 'releases.win-x64.json'
    $package = "Games-$Version-win-x64-full.nupkg"
    $expected = @($setup, $feed, $package, 'assets.win-x64.json', 'RELEASES-win-x64')
    $actual = @(Get-ChildItem -LiteralPath $Directory -Force)
    if ($actual.Count -ne $expected.Count -or @($actual | Where-Object {
        $_.PSIsContainer -or $_.Name -cnotin $expected -or $_.Length -eq 0 -or ($_.Attributes -band [IO.FileAttributes]::ReparsePoint)
    }).Count) { throw "Unexpected pinned vpk output: $($actual.Name -join ', ')" }

    if ((Get-GamesPeMachine (Join-Path $Directory $setup)) -notin @(0x14c, 0x8664)) { throw 'Unexpected Setup PE architecture' }
    $packageFile = Get-Item -LiteralPath (Join-Path $Directory $package)
    $feedAssets = @((Get-Content -LiteralPath (Join-Path $Directory $feed) -Raw | ConvertFrom-Json -AsHashtable).Assets)
    if ($feedAssets.Count -ne 1) { throw 'Expected exactly one full package in the pinned vpk feed' }
    $asset = $feedAssets[0]
    if ($asset.PackageId -cne 'Games' -or $asset.Version -cne $Version -or $asset.Type -cne 'Full' -or
        $asset.FileName -cne $package -or $asset.Size -ne $packageFile.Length) { throw 'Unexpected pinned vpk feed identity or package size' }
    foreach ($algorithm in @('SHA256', 'SHA1')) {
        if ($asset[$algorithm] -ine (Get-FileHash -LiteralPath $packageFile.FullName -Algorithm $algorithm).Hash) {
            throw "Velopack feed $algorithm does not match the full package"
        }
    }

    Test-GamesSetupBundle -Path (Join-Path $Directory $setup) -PackageSize $packageFile.Length -PackageHash $asset.SHA256
    $publishFiles = Get-GamesPublishFiles $PublishDirectory
    # The pinned packer also stores these files at the ZIP root for its installer UI.
    $artwork = [Collections.Generic.Dictionary[string,string]]::new([StringComparer]::Ordinal)
    $artwork.Add('setup.ico', 'Assets/Games.ico')
    $artwork.Add('splashimage.png', 'Assets/Games.png')
    $generated = @('sq.version', 'Squirrel.exe', 'Games_ExecutionStub.exe')
    foreach ($name in $generated) {
        if ($publishFiles.ContainsKey($name)) { throw "Publish output collides with generated Velopack file: $name" }
    }
    $archive = [IO.Compression.ZipFile]::OpenRead($packageFile.FullName)
    try {
        $entries = [Collections.Generic.HashSet[string]]::new([StringComparer]::OrdinalIgnoreCase)
        $payload = [Collections.Generic.HashSet[string]]::new([StringComparer]::OrdinalIgnoreCase)
        foreach ($entry in $archive.Entries) {
            $name = $entry.FullName
            $isSymlink = (($entry.ExternalAttributes -shr 16) -band 0xf000) -eq 0xa000
            if ($name -match '[\\:*?"<>|\x00-\x1f]|(^|/)\.{1,2}(/|$)|(^|/) |[. ](/|$)|^/|//|/$' -or $isSymlink -or -not $entries.Add($name)) {
                throw "Unsafe/duplicate package entry: $name"
            }
            if (-not $name.StartsWith('lib/app/', [StringComparison]::Ordinal)) {
                if ($artwork.ContainsKey($name)) {
                    $relative = $artwork[$name]
                    if (-not $publishFiles.ContainsKey($relative)) { throw "Missing native publish artwork: $relative" }
                    $expectedFile = $publishFiles[$relative]
                    $stream = $entry.Open()
                    try {
                        if ($entry.Length -eq 0 -or $entry.Length -ne $expectedFile.Length -or
                            (Get-FileHash -InputStream $stream -Algorithm SHA256).Hash -cne (Get-FileHash -LiteralPath $expectedFile.FullName).Hash) {
                            throw "Packaged installer artwork differs from native publish: $name"
                        }
                    } finally { $stream.Dispose() }
                } elseif ($name -cnotin @('Games.nuspec', '[Content_Types].xml', '_rels/.rels')) { throw "Unexpected package entry: $name" }
                continue
            }
            $relative = $name.Substring('lib/app/'.Length)
            $null = $payload.Add($relative)
            if ($relative -cin $generated -and $entry.Length -gt 0) { continue }
            if (-not $publishFiles.ContainsKey($relative)) { throw "Unexpected payload: $relative" }
            $expectedFile = $publishFiles[$relative]
            $expectedRelative = [IO.Path]::GetRelativePath($PublishDirectory, $expectedFile.FullName).Replace([IO.Path]::DirectorySeparatorChar, '/')
            $stream = $entry.Open()
            try {
                if ($expectedRelative -cne $relative -or $entry.Length -ne $expectedFile.Length -or
                    (Get-FileHash -InputStream $stream -Algorithm SHA256).Hash -cne (Get-FileHash -LiteralPath $expectedFile.FullName).Hash) {
                    throw "Packaged payload differs from native publish: $relative"
                }
            } finally { $stream.Dispose() }
        }
        foreach ($name in @($publishFiles.Keys) + $generated) {
            if (-not $payload.Contains($name)) { throw "Missing packaged payload: $name" }
        }
        foreach ($name in $artwork.Keys) {
            if (-not $archive.GetEntry($name)) { throw "Missing packaged installer artwork: $name" }
        }
        $nuspec = $archive.GetEntry('Games.nuspec')
        if (-not $nuspec -or $nuspec.Length -gt 65536) { throw 'Missing/invalid Games.nuspec' }
        $reader = [IO.StreamReader]::new($nuspec.Open())
        try { [xml]$metadata = $reader.ReadToEnd() } finally { $reader.Dispose() }
        $identity = $metadata.package.metadata
        if ($identity.id -cne 'Games' -or $identity.version -cne $Version -or $identity.channel -cne 'win-x64' -or
            $identity.mainExe -cne 'Games.exe' -or $identity.os -cne 'win' -or $identity.rid -cne 'win-x64' -or
            $identity.machineArchitecture -cne 'x64' -or $identity.runtimeDependencies -cne 'vcredist143-x64') { throw 'Unexpected Games.nuspec identity' }
    } finally { $archive.Dispose() }
    $setup; $feed; $package
}
