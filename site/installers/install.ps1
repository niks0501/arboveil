param([ValidateSet('install','uninstall')][string]$Action = 'install')
$ErrorActionPreference = 'Stop'
$version = '@VERSION@'
if ($env:OS -ne 'Windows_NT') { throw 'Windows only' }
$cpu = switch ([Runtime.InteropServices.RuntimeInformation]::OSArchitecture.ToString()) {
    'X64' { 'amd64' }
    'Arm64' { 'arm64' }
    default { throw 'Unsupported architecture' }
}
switch ($cpu) {
@TARGETS@
}
function Assert-Version($Path) {
    $found = & $Path --version
    if ($LASTEXITCODE -ne 0 -or $found -isnot [string] -or $found -cne "arboveil $version (windows/$cpu)") {
        throw 'Wrong version or platform'
    }
}
function Get-Digest($Path) {
    (Get-FileHash -LiteralPath $Path -Algorithm SHA256).Hash
}
function Test-Regular($Path) {
    # Enumerate the directory so even a dangling reparse point is a collision.
    $item = Get-ChildItem -LiteralPath $dir -Force | Where-Object Name -eq ([IO.Path]::GetFileName($Path))
    if (!$item) { return $false }
    if ($item.PSIsContainer -or $item.LinkType -or ($item.Attributes -band [IO.FileAttributes]::ReparsePoint)) {
        throw "Not a regular file: $Path"
    }
    return $true
}
$dir = if ($env:ARBOVEIL_INSTALL_DIR) { $env:ARBOVEIL_INSTALL_DIR } else { Join-Path $env:LOCALAPPDATA 'Arboveil\bin' }
if ($dir -notmatch '^[A-Za-z]:\\[^:;/\r\n]+$' -or $dir -match '\\[.]{1,2}(\\|$)') {
    throw 'Use an absolute local install directory'
}
# Windows can supply a short path for a user directory. Check links and resolution on its expanded spelling.
$dir = [IO.Path]::GetFullPath($dir).TrimEnd('\')
if ($dir.Length -le 3) { throw 'Use a user directory, not a drive root' }
for ($parent = [IO.DirectoryInfo]::new($dir); $parent; $parent = $parent.Parent) {
    if ($parent.Exists -and ($parent.Attributes -band [IO.FileAttributes]::ReparsePoint)) { throw 'Use a directory without links' }
}
if ($Action -eq 'install') { [void][IO.Directory]::CreateDirectory($dir) }
$bin = Join-Path $dir 'arboveil.exe'
$receipt = Join-Path $dir '.arboveil-direct'
$lock = Join-Path $dir '.arboveil-install.lock'
$old = Join-Path $lock 'old.exe'
$backup = Join-Path $lock 'old-receipt'
$originalPath = $env:Path
$cleanup = $true
$rollback = $false
$restoreReceipt = $false
[void](New-Item -ItemType Directory -Path $lock)
try {
    $managed = Test-Regular $bin
    if ($managed -ne (Test-Regular $receipt)) { throw 'Not a direct install; use the original manager' }
    if ($managed) {
        $record = [IO.File]::ReadAllText($receipt)
        if ($record -cnotmatch '\Aarboveil-direct (\d+\.\d+\.\d+) ([A-F0-9]{64})\z' -or (Get-Digest $bin) -ne $Matches[2]) {
            throw 'Unrecognized or modified installation'
        }
        if ([version]$Matches[1] -gt [version]$version) { throw 'Refusing downgrade' }
    }
    if ($Action -eq 'uninstall') {
        if (!$managed) { throw 'No direct install here' }
        [IO.File]::Move($bin, $old)
        $rollback = $true
        [IO.File]::Move($receipt, $backup)
        $rollback = $false
        Write-Output "Removed $bin and its receipt only."
        return
    }
    $archive = Join-Path $lock $name
    Invoke-WebRequest -UseBasicParsing "https://github.com/niks0501/arboveil/releases/download/v$version/$name" -OutFile $archive
    if ((Get-Digest $archive) -ne $expected) { throw 'Archive checksum mismatch' }
    Add-Type -AssemblyName System.IO.Compression.FileSystem
    $new = Join-Path $lock 'arboveil.exe'
    $zip = [IO.Compression.ZipFile]::OpenRead($archive)
    try {
        $entry = $zip.Entries[0]
        $type = ($entry.ExternalAttributes -shr 16) -band 0xf000
        if ($zip.Entries.Count -ne 1 -or $entry.FullName -cne 'arboveil.exe' -or $type -notin 0,0x8000 -or ($entry.ExternalAttributes -band 0x410)) {
            throw 'Unexpected ZIP member'
        }
        [IO.Compression.ZipFileExtensions]::ExtractToFile($entry, $new)
    } finally { $zip.Dispose() }
    Assert-Version $new
    $next = Join-Path $lock 'new-receipt'
    [IO.File]::WriteAllText($next, "arboveil-direct $version $(Get-Digest $new)")
    if ($managed) { [IO.File]::Replace($new, $bin, $old) } else { [IO.File]::Move($new, $bin) }
    $rollback = $true
    if ($managed) { [IO.File]::Replace($next, $receipt, $backup) } else { [IO.File]::Move($next, $receipt) }
    $restoreReceipt = $true
    $env:Path = "$dir;$originalPath"
    $resolved = Get-Command arboveil
    if ($resolved.CommandType -ne 'Application' -or $resolved.Path -ne $bin) { throw 'Another command shadows Arboveil' }
    Assert-Version $resolved.Path
    $rollback = $false
    Write-Output "arboveil $version (windows/$cpu) at $bin"
    $quoted = $dir.Replace("'", "''")
    Write-Output "Current shell: `$env:Path = '$quoted;' + `$env:Path; arboveil --version"
    Write-Output "For future sessions add $dir to your user or service PATH, or configure the absolute executable. Restart the agent or service."
    Write-Output 'To remove only this direct install, use the verified uninstall command with the same directory.'
} finally {
    $env:Path = $originalPath
    if ($rollback) {
        $cleanup = $false
        if ($managed) {
            if ($Action -eq 'uninstall') { [IO.File]::Move($old, $bin) }
            else { [IO.File]::Replace($old, $bin, (Join-Path $lock 'failed.exe')) }
        } else { [IO.File]::Delete($bin) }
        if ($restoreReceipt) {
            if ($managed) { [IO.File]::Replace($backup, $receipt, (Join-Path $lock 'failed-receipt')) }
            else { [IO.File]::Delete($receipt) }
        }
        $cleanup = $true
    }
    if ($cleanup) { Remove-Item -LiteralPath $lock -Recurse -Force }
}
