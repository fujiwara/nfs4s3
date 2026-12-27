# Checks a share of Samba on a FUSE mount with a client of Windows, by hand:
# what a program of Windows does that smbclient does not (linux-fuse-samba.sh).
# There is no virtual machine of Windows in the tests, so this runs on a
# machine with Windows against a share that scripts/windows-smb-server.sh
# started:
#
#   powershell -ExecutionPolicy Bypass -File windows-smb-check.ps1 -Server HOST -Password PASSWORD
#
# It connects the share to a free drive letter, runs every check in a new
# directory of the share, and says PASS, FAIL or SKIP for each: a check
# that fails does not stop the others. It ends with 1 when one failed.
#
#   -Path DIR   runs the checks in that directory instead of a share. On a
#               disk of the machine (NTFS) this says which failures are
#               those of the script and not of the share.
#   -LargeMB N  the size of the large file (default 256).
#
# It runs with the PowerShell that comes with Windows (5.1) and needs
# nothing else; with git on the path it clones a repository to the share.
# The file is ASCII, as that PowerShell reads a script without a mark of its
# encoding in the code page of the machine.
param(
    [string]$Server,
    [string]$Share = 'fs',
    [string]$User = 'nfs4s3',
    [string]$Password,
    [string]$Path,
    [int]$LargeMB = 256
)
Set-StrictMode -Version 2
$ErrorActionPreference = 'Stop'

Write-Host 'NFS4S3-TEST-BEGIN'
Write-Host ("PowerShell {0}, {1}" -f $PSVersionTable.PSVersion, [Environment]::OSVersion.VersionString)

$script:passed = 0
$script:failed = 0
$script:skipped = 0

# Check NAME { ... } runs a check. It fails when the block throws.
function Check([string]$Name, [scriptblock]$Body) {
    try {
        & $Body
        $script:passed++
        Write-Host "PASS  $Name"
    } catch {
        $message = $_.Exception.Message
        if ($message -like 'SKIP:*') {
            $script:skipped++
            Write-Host "SKIP  $Name ($($message.Substring(5).Trim()))"
        } else {
            $script:failed++
            Write-Host "FAIL  $Name"
            Write-Host "      $message"
            # Where in the check: the lines of this file, the innermost first.
            $where = @($_.ScriptStackTrace -split "`r?`n" | Where-Object { $_ -notmatch '^at (Assert|Check),' }) | Select-Object -First 2
            Write-Host "      $($where -join "`n      ")"
        }
    }
}
function Assert($Condition, [string]$Message) {
    if (-not $Condition) { throw $Message }
}
function Skip([string]$Why) {
    throw "SKIP: $Why"
}
# Fails { ... } says whether the block throws.
function Fails([scriptblock]$Body) {
    try {
        & $Body | Out-Null
        return $false
    } catch {
        return $true
    }
}
function Info([string]$Message) {
    Write-Host "INFO  $Message"
}
function Hash([string]$File) {
    (Get-FileHash -Algorithm SHA256 -LiteralPath $File).Hash
}
# The files of a directory with their contents, as lines.
function Tree([string]$Dir) {
    $files = Get-ChildItem -LiteralPath $Dir -Recurse -Force | Where-Object { -not $_.PSIsContainer } | Sort-Object FullName
    @($files | ForEach-Object { $_.FullName.Substring($Dir.Length) + ' ' + (Hash $_.FullName) }) -join "`n"
}
function New-RandomFile([string]$File, [int]$MB) {
    $random = [System.Security.Cryptography.RandomNumberGenerator]::Create()
    $buffer = New-Object byte[] (1MB)
    $stream = [IO.File]::Create($File)
    try {
        for ($i = 0; $i -lt $MB; $i++) {
            $random.GetBytes($buffer)
            $stream.Write($buffer, 0, $buffer.Length)
        }
    } finally {
        $stream.Close()
    }
}
# A path longer than 260 characters needs this prefix.
function Long([string]$File) {
    if ($File.StartsWith('\\')) {
        return '\\?\UNC\' + $File.Substring(2)
    }
    return '\\?\' + $File
}
function Is-Windows {
    [Environment]::OSVersion.Platform -eq [PlatformID]::Win32NT
}

$drive = $null
function Connect-Share {
    & net.exe use $drive "\\$Server\$Share" $Password "/user:$User" /persistent:no | Out-Null
    if ($LASTEXITCODE -ne 0) { throw "net use ended with $LASTEXITCODE" }
}
function Disconnect-Share {
    & net.exe use $drive /delete /y | Out-Null
    if ($LASTEXITCODE -ne 0) { throw "net use /delete ended with $LASTEXITCODE" }
}
if (-not $Path) {
    if (-not $Server -or -not $Password) {
        throw 'give -Server and -Password, or -Path'
    }
    $letter = [char[]](90..68) | Where-Object { -not (Test-Path "${_}:\") } | Select-Object -First 1
    $drive = "${letter}:"
    Connect-Share
    $Path = "$drive\"
    Write-Host "\\$Server\$Share is $drive"
}
$Path = (Resolve-Path -LiteralPath $Path).ProviderPath
$top = Join-Path $Path "windows-check.$PID"
$tmp = Join-Path ([IO.Path]::GetTempPath()) "nfs4s3-check.$PID"
New-Item -ItemType Directory -Path $top | Out-Null
New-Item -ItemType Directory -Path $tmp | Out-Null
# Where the programs are that the checks ran.
$ran = Join-Path $top 'programs'

try {
    Check 'the size of the file system' {
        if (-not $drive) { Skip 'not a share' }
        $info = New-Object IO.DriveInfo $drive
        Info ("{0} bytes in all, {1} free, file system {2}" -f $info.TotalSize, $info.AvailableFreeSpace, $info.DriveFormat)
        Assert ($info.AvailableFreeSpace -gt 0) 'no free space'
    }

    Check 'files and directories' {
        $dir = Join-Path $top 'dir'
        New-Item -ItemType Directory -Path $dir | Out-Null
        $a = Join-Path $dir 'a.txt'
        Set-Content -LiteralPath $a -Value 'hello'
        Assert ((Get-Content -LiteralPath $a) -eq 'hello') 'the file does not have what was written'
        Add-Content -LiteralPath $a -Value 'more'
        Assert (@(Get-Content -LiteralPath $a).Count -eq 2) 'the file does not have the line that was appended'
        Rename-Item -LiteralPath $a -NewName 'b.txt'
        $b = Join-Path $dir 'b.txt'
        Assert (-not (Test-Path -LiteralPath $a)) 'the old name is there after a rename'
        Assert (@(Get-Content -LiteralPath $b)[1] -eq 'more') 'the renamed file has other contents'
        Copy-Item -LiteralPath $b -Destination (Join-Path $dir 'c.txt')
        Assert ((Hash $b) -eq (Hash (Join-Path $dir 'c.txt'))) 'a copy differs'
        $sub = Join-Path $dir 'sub'
        New-Item -ItemType Directory -Path $sub | Out-Null
        Move-Item -LiteralPath $b -Destination $sub
        Assert (Test-Path -LiteralPath (Join-Path $sub 'b.txt')) 'a file did not move into a directory'
        Move-Item -LiteralPath $sub -Destination (Join-Path $dir 'moved')
        Assert (Test-Path -LiteralPath (Join-Path $dir 'moved\b.txt')) 'a directory did not move with its file'
        Assert (Fails { [IO.Directory]::Delete((Join-Path $dir 'moved')) }) 'a directory with a file was removed'
        $stream = [IO.File]::Open((Join-Path $dir 'c.txt'), 'Open', 'ReadWrite')
        $stream.SetLength(3)
        $stream.Close()
        Assert ([IO.File]::ReadAllText((Join-Path $dir 'c.txt')) -eq 'hel') 'a file that was cut has other contents'
        Remove-Item -LiteralPath $dir -Recurse -Force
        Assert (-not (Test-Path -LiteralPath $dir)) 'the directory is there after it was removed'
    }

    # As a program does that saves a document: another file, then over the old one.
    Check 'a file replaces another' {
        $doc = Join-Path $top 'doc.txt'
        $new = Join-Path $top 'doc.tmp'
        Set-Content -LiteralPath $doc -Value 'old'
        Set-Content -LiteralPath $new -Value 'new'
        Move-Item -LiteralPath $new -Destination $doc -Force
        Assert ((Get-Content -LiteralPath $doc) -eq 'new') 'the document is not the new one after a move over it'
        Assert (-not (Test-Path -LiteralPath $new)) 'the other file is still there'
        Set-Content -LiteralPath $new -Value 'newer'
        $backup = Join-Path $top 'doc.bak'
        [IO.File]::Replace($new, $doc, $backup)
        Assert ((Get-Content -LiteralPath $doc) -eq 'newer') 'the document is not the new one after ReplaceFile'
        Assert ((Get-Content -LiteralPath $backup) -eq 'new') 'the backup of ReplaceFile is not the old document'
        Remove-Item -LiteralPath $doc, $backup
    }

    Check 'names without regard to case' {
        $dir = Join-Path $top 'case'
        New-Item -ItemType Directory -Path $dir | Out-Null
        Set-Content -LiteralPath (Join-Path $dir 'Case.txt') -Value 'one'
        Assert (Test-Path -LiteralPath (Join-Path $dir 'case.TXT')) 'the file is not found in another case'
        Set-Content -LiteralPath (Join-Path $dir 'CASE.TXT') -Value 'two'
        $names = @(Get-ChildItem -LiteralPath $dir | ForEach-Object { $_.Name })
        Assert ($names.Count -eq 1) "the directory has $($names.Count) names: $names"
        Assert ($names[0] -ceq 'Case.txt') "the name became $($names[0])"
        Assert ((Get-Content -LiteralPath (Join-Path $dir 'case.txt')) -eq 'two') 'the write in another case went elsewhere'
        Rename-Item -LiteralPath (Join-Path $dir 'Case.txt') -NewName 'CASE.txt'
        $names = @(Get-ChildItem -LiteralPath $dir | ForEach-Object { $_.Name })
        Assert ($names.Count -eq 1 -and $names[0] -ceq 'CASE.txt') "a rename to another case left $names"
        Remove-Item -LiteralPath $dir -Recurse -Force
    }

    Check 'names in other scripts, and with spaces' {
        $dir = Join-Path $top 'names'
        New-Item -ItemType Directory -Path $dir | Out-Null
        $japanese = -join ([char[]](0x65E5, 0x672C, 0x8A9E, 0x306E, 0x30D5, 0x30A1, 0x30A4, 0x30EB))
        $wanted = @(
            "$japanese.txt",
            'with spaces and (brackets) & more.txt',
            ('face ' + [char]::ConvertFromUtf32(0x1F600) + '.txt'),
            ('e' + [char]0x0301 + ' and ' + [char]0x00E9 + '.txt')
        )
        foreach ($name in $wanted) {
            Set-Content -LiteralPath (Join-Path $dir $name) -Value $name -Encoding UTF8
        }
        $names = @(Get-ChildItem -LiteralPath $dir | ForEach-Object { $_.Name })
        foreach ($name in $wanted) {
            Assert ($names -ccontains $name) "the name $name is not listed as it was given"
            Assert ((Get-Content -LiteralPath (Join-Path $dir $name) -Encoding UTF8) -eq $name) "the file $name has other contents"
        }
        Remove-Item -LiteralPath $dir -Recurse -Force
    }

    Check 'long names and long paths' {
        if (-not (Is-Windows)) { Skip 'the prefix of long paths is of Windows' }
        $name = ('a' * 251) + '.txt'
        $file = Long (Join-Path $top $name)
        [IO.File]::WriteAllText($file, 'long')
        Assert ([IO.File]::ReadAllText($file) -eq 'long') 'a file with a name of 255 characters has other contents'
        [IO.File]::Delete($file)
        Assert (Fails { [IO.File]::WriteAllText((Long (Join-Path $top (('a' * 252) + '.txt'))), 'x') }) 'a name of 256 characters was taken'
        $deep = Join-Path $top 'deep'
        $dir = $deep
        foreach ($i in 1..5) { $dir = Join-Path $dir ("$i" + ('d' * 99)) }
        [IO.Directory]::CreateDirectory((Long $dir)) | Out-Null
        $file = Long (Join-Path $dir 'file.txt')
        [IO.File]::WriteAllText($file, 'deep')
        Assert ([IO.File]::ReadAllText($file) -eq 'deep') 'a file below 500 characters of directories has other contents'
        [IO.Directory]::Delete((Long $deep), $true)
        Assert (-not (Test-Path -LiteralPath $deep)) 'the deep directories are there after they were removed'
        # Windows counts 255 characters, the file system 255 bytes of UTF-8.
        $wide = Long (Join-Path $top ((([string][char]0x3042) * 100) + '.txt'))
        if (Fails { [IO.File]::WriteAllText($wide, 'x') }) {
            Info 'a name of 100 Japanese characters (300 bytes) is refused'
        } else {
            Info 'a name of 100 Japanese characters (300 bytes) is taken'
            [IO.File]::Delete($wide)
        }
    }

    Check 'times of a file' {
        $file = Join-Path $top 'times.txt'
        Set-Content -LiteralPath $file -Value 'x'
        $written = New-Object datetime 2001, 2, 3, 4, 5, 6, ([DateTimeKind]::Utc)
        $created = New-Object datetime 1999, 12, 31, 23, 59, 58, ([DateTimeKind]::Utc)
        (Get-Item -LiteralPath $file).LastWriteTimeUtc = $written
        (Get-Item -LiteralPath $file).CreationTimeUtc = $created
        $item = Get-Item -LiteralPath $file
        Assert ($item.LastWriteTimeUtc -eq $written) "the time of the last write is $($item.LastWriteTimeUtc.ToString('o'))"
        Assert ($item.CreationTimeUtc -eq $created) "the time of creation is $($item.CreationTimeUtc.ToString('o'))"
        # Reading does not change them.
        Get-Content -LiteralPath $file | Out-Null
        Assert ((Get-Item -LiteralPath $file).LastWriteTimeUtc -eq $written) 'reading changed the time of the last write'
        # 100 ns, the unit of Windows.
        $fine = $written.AddTicks(1234567)
        (Get-Item -LiteralPath $file).LastWriteTimeUtc = $fine
        Assert ((Get-Item -LiteralPath $file).LastWriteTimeUtc -eq $fine) "a time with parts of a second became $((Get-Item -LiteralPath $file).LastWriteTimeUtc.ToString('o'))"
        Remove-Item -LiteralPath $file
    }

    Check 'attributes: read-only and hidden' {
        $dir = Join-Path $top 'attributes'
        New-Item -ItemType Directory -Path $dir | Out-Null
        $file = Join-Path $dir 'file.txt'
        Set-Content -LiteralPath $file -Value 'x'
        Set-ItemProperty -LiteralPath $file -Name IsReadOnly -Value $true
        Assert ((Get-Item -LiteralPath $file).IsReadOnly) 'the file is not read-only after it was made so'
        Assert (Fails { Add-Content -LiteralPath $file -Value 'y' }) 'a read-only file was written'
        Set-ItemProperty -LiteralPath $file -Name IsReadOnly -Value $false
        Add-Content -LiteralPath $file -Value 'y'
        if (-not (Is-Windows)) { Skip 'hidden files are of Windows' }
        $item = Get-Item -LiteralPath $file
        $item.Attributes = $item.Attributes -bor [IO.FileAttributes]::Hidden
        Assert (@(Get-ChildItem -LiteralPath $dir).Count -eq 0) 'a hidden file is listed'
        Assert (@(Get-ChildItem -LiteralPath $dir -Force).Count -eq 1) 'a hidden file is gone'
        Assert ((Get-Item -LiteralPath $file -Force).Attributes -band [IO.FileAttributes]::Hidden) 'the file is not hidden'
        Remove-Item -LiteralPath $dir -Recurse -Force
    }

    # An entry that the mode of a file cannot say.
    Check 'an access control list' {
        if (-not (Is-Windows)) { Skip 'icacls is of Windows' }
        $file = Join-Path $top 'acl.txt'
        Set-Content -LiteralPath $file -Value 'x'
        # Everyone, by its identifier: its name depends on the language.
        & icacls.exe $file /deny '*S-1-1-0:(WDAC)' | Out-Null
        Assert ($LASTEXITCODE -eq 0) "icacls /deny ended with $LASTEXITCODE"
        $denied = @((Get-Acl -LiteralPath $file).Access | Where-Object { $_.AccessControlType -eq 'Deny' })
        Assert ($denied.Count -eq 1) "the list has $($denied.Count) entries that deny"
        $who = $denied[0].IdentityReference.Translate([Security.Principal.SecurityIdentifier]).Value
        Assert ($who -eq 'S-1-1-0') "the entry that denies is for $who"
        & icacls.exe $file /remove:d '*S-1-1-0' | Out-Null
        Assert ($LASTEXITCODE -eq 0) "icacls /remove:d ended with $LASTEXITCODE"
        $denied = @((Get-Acl -LiteralPath $file).Access | Where-Object { $_.AccessControlType -eq 'Deny' })
        Assert ($denied.Count -eq 0) 'the entry is there after it was removed'
        Remove-Item -LiteralPath $file
    }

    Check 'how an open file is shared' {
        $file = Join-Path $top 'shared.txt'
        $other = Join-Path $top 'shared-renamed.txt'
        Set-Content -LiteralPath $file -Value 'x'
        $alone = [IO.File]::Open($file, 'Open', 'ReadWrite', 'None')
        try {
            Assert (Fails { ([IO.File]::Open($file, 'Open', 'Read', 'ReadWrite')).Close() }) 'a file that is open for nobody else was opened'
            Assert (Fails { [IO.File]::Delete($file) }) 'a file that is open for nobody else was removed'
        } finally {
            $alone.Close()
        }
        $kept = [IO.File]::Open($file, 'Open', 'Read', 'ReadWrite')
        try {
            ([IO.File]::Open($file, 'Open', 'Read', 'ReadWrite')).Close()
            Assert (Fails { [IO.File]::Move($file, $other) }) 'a file was renamed that is open and not shared for that'
            Assert (Fails { [IO.File]::Delete($file) }) 'a file was removed that is open and not shared for that'
        } finally {
            $kept.Close()
        }
        # Shared for removing: the name goes when the file is closed, at the latest.
        $doomed = [IO.File]::Open($file, 'Open', 'Read', ([IO.FileShare]'ReadWrite, Delete'))
        try {
            [IO.File]::Delete($file)
            $bytes = New-Object byte[] 1
            Assert ($doomed.Read($bytes, 0, 1) -eq 1) 'a file that was removed while open cannot be read'
        } finally {
            $doomed.Close()
        }
        Assert (-not (Test-Path -LiteralPath $file)) 'the file is there after it was removed and closed'
    }

    Check 'locks of ranges' {
        if (-not (Is-Windows)) { Skip 'the locks of Windows refuse reads' }
        $file = Join-Path $top 'locked.bin'
        [IO.File]::WriteAllBytes($file, (New-Object byte[] 200))
        $share = [IO.FileShare]'ReadWrite'
        $holder = [IO.File]::Open($file, 'Open', 'ReadWrite', $share)
        $other = [IO.File]::Open($file, 'Open', 'ReadWrite', $share)
        try {
            $bytes = New-Object byte[] 4
            $holder.Lock(0, 10)
            Assert (Fails { $other.Position = 0; $other.Read($bytes, 0, 4) }) 'a locked range was read through another handle'
            Assert (Fails { $other.Lock(5, 10) }) 'a range was locked twice'
            $other.Position = 100
            Assert ($other.Read($bytes, 0, 4) -eq 4) 'outside of the lock nothing was read'
            $other.Lock(100, 10)
            $other.Unlock(100, 10)
            $holder.Unlock(0, 10)
            $other.Position = 0
            Assert ($other.Read($bytes, 0, 4) -eq 4) 'the range cannot be read after the lock is gone'
        } finally {
            $holder.Close()
            $other.Close()
        }
        Remove-Item -LiteralPath $file
    }

    # Where a browser says where a download came from.
    Check 'a stream of a file' {
        if (-not (Is-Windows)) { Skip 'streams are of Windows' }
        $file = Join-Path $top 'stream.txt'
        Set-Content -LiteralPath $file -Value 'the file'
        Set-Content -LiteralPath $file -Stream 'Zone.Identifier' -Value "[ZoneTransfer]`r`nZoneId=3"
        Set-Content -LiteralPath $file -Stream 'other' -Value 'in the stream'
        Assert ((Get-Content -LiteralPath $file) -eq 'the file') 'the file changed with its stream'
        Assert ((Get-Content -LiteralPath $file -Stream 'other') -eq 'in the stream') 'the stream has other contents'
        $streams = @(Get-Item -LiteralPath $file -Stream * | ForEach-Object { $_.Stream })
        Assert ($streams -contains 'Zone.Identifier' -and $streams -contains 'other') "the streams are $streams"
        $copy = Join-Path $top 'stream-copy.txt'
        Copy-Item -LiteralPath $file -Destination $copy
        Assert ((Get-Content -LiteralPath $copy -Stream 'other') -eq 'in the stream') 'a copy is without the stream'
        Remove-Item -LiteralPath $file -Stream 'other'
        $streams = @(Get-Item -LiteralPath $file -Stream * | ForEach-Object { $_.Stream })
        Assert ($streams -notcontains 'other') 'the stream is there after it was removed'
        Remove-Item -LiteralPath $file, $copy
    }

    Check 'a notification of a change' {
        $dir = Join-Path $top 'watched'
        New-Item -ItemType Directory -Path $dir | Out-Null
        $watcher = New-Object IO.FileSystemWatcher $dir
        $id = "nfs4s3-check-$PID"
        Register-ObjectEvent -InputObject $watcher -EventName Created -SourceIdentifier $id | Out-Null
        try {
            $watcher.EnableRaisingEvents = $true
            Set-Content -LiteralPath (Join-Path $dir 'made.txt') -Value 'x'
            $notified = Wait-Event -SourceIdentifier $id -Timeout 60
            Assert ($null -ne $notified) 'no notification in 60 seconds'
            Assert ($notified.SourceEventArgs.Name -eq 'made.txt') "the notification is about $($notified.SourceEventArgs.Name)"
        } finally {
            $watcher.Dispose()
            Unregister-Event -SourceIdentifier $id
            Get-Event -SourceIdentifier $id -ErrorAction SilentlyContinue | Remove-Event
        }
        Remove-Item -LiteralPath $dir -Recurse -Force
    }

    Check 'a sparse file' {
        if (-not (Is-Windows)) { Skip 'fsutil is of Windows' }
        $file = Join-Path $top 'sparse.bin'
        [IO.File]::WriteAllBytes($file, (New-Object byte[] 1))
        $said = & fsutil.exe sparse setflag $file
        Assert ($LASTEXITCODE -eq 0) "fsutil sparse setflag ended with $LASTEXITCODE`: $said"
        Assert ((Get-Item -LiteralPath $file).Attributes -band [IO.FileAttributes]::SparseFile) 'the file is not sparse after it was made so'
        $stream = [IO.File]::Open($file, 'Open', 'ReadWrite')
        try {
            $stream.SetLength(1GB)
            $stream.Position = 1GB - 1
            $stream.WriteByte(7)
            $stream.Position = 500MB
            $bytes = New-Object byte[] 4096
            Assert ($stream.Read($bytes, 0, 4096) -eq 4096) 'the hole cannot be read'
            Assert (@($bytes | Where-Object { $_ -ne 0 }).Count -eq 0) 'the hole is not zeros'
            $stream.Position = 1GB - 1
            Assert ($stream.ReadByte() -eq 7) 'the byte after the hole is another'
        } finally {
            $stream.Close()
        }
        Assert ((Get-Item -LiteralPath $file).Length -eq 1GB) "the file has $((Get-Item -LiteralPath $file).Length) bytes"
        Remove-Item -LiteralPath $file
    }

    Check 'many small files' {
        $dir = Join-Path $top 'many'
        New-Item -ItemType Directory -Path $dir | Out-Null
        foreach ($i in 1..300) {
            [IO.File]::WriteAllText((Join-Path $dir "f$i.txt"), "file $i")
        }
        Assert (@(Get-ChildItem -LiteralPath $dir).Count -eq 300) 'the directory does not list 300 files'
        Assert ([IO.File]::ReadAllText((Join-Path $dir 'f300.txt')) -eq 'file 300') 'the last file has other contents'
        Remove-Item -LiteralPath $dir -Recurse -Force
        Assert (-not (Test-Path -LiteralPath $dir)) 'the directory is there after it was removed'
    }

    # A copy that keeps the times, and finds nothing to copy the second time.
    Check 'robocopy' {
        if (-not (Is-Windows)) { Skip 'robocopy is of Windows' }
        $source = Join-Path $tmp 'tree'
        foreach ($d in 1..5) {
            $dir = Join-Path $source "dir$d\sub"
            New-Item -ItemType Directory -Path $dir | Out-Null
            foreach ($i in 1..40) {
                [IO.File]::WriteAllText((Join-Path $dir "f$i.txt"), "dir $d file $i")
            }
        }
        New-RandomFile (Join-Path $source 'big.bin') 5
        (Get-Item -LiteralPath (Join-Path $source 'dir1\sub\f1.txt')).LastWriteTimeUtc = New-Object datetime 2010, 1, 2, 3, 4, 5, ([DateTimeKind]::Utc)
        $there = Join-Path $top 'tree'
        $options = @('/E', '/COPY:DAT', '/DCOPY:DAT', '/R:1', '/W:1', '/NP', '/NFL', '/NDL', '/NJH', '/NJS')
        & robocopy.exe $source $there @options | Out-Null
        Assert ($LASTEXITCODE -eq 1) "robocopy to the share ended with $LASTEXITCODE"
        Assert ((Tree $source) -eq (Tree $there)) 'the copy differs'
        $time = (Get-Item -LiteralPath (Join-Path $there 'dir1\sub\f1.txt')).LastWriteTimeUtc
        Assert ($time.Year -eq 2010) "the copy of a file of 2010 is of $($time.ToString('o'))"
        & robocopy.exe $source $there @options | Out-Null
        Assert ($LASTEXITCODE -eq 0) "robocopy found something to copy the second time: it ended with $LASTEXITCODE"
        $back = Join-Path $tmp 'tree-back'
        & robocopy.exe $there $back @options | Out-Null
        Assert ($LASTEXITCODE -eq 1) "robocopy from the share ended with $LASTEXITCODE"
        Assert ((Tree $source) -eq (Tree $back)) 'the copy that came back differs'
        Remove-Item -LiteralPath $there -Recurse -Force
    }

    Check "a file of $LargeMB MB" {
        $local = Join-Path $tmp 'large.bin'
        $there = Join-Path $top 'large.bin'
        New-RandomFile $local $LargeMB
        Copy-Item -LiteralPath $local -Destination $there
        Assert ((Hash $local) -eq (Hash $there)) 'the copy differs'
        # A part in the middle is written again, in both.
        $random = [System.Security.Cryptography.RandomNumberGenerator]::Create()
        $part = New-Object byte[] (3MB)
        $random.GetBytes($part)
        foreach ($file in $local, $there) {
            $stream = [IO.File]::Open($file, 'Open', 'ReadWrite')
            try {
                $stream.Position = [long][Math]::Floor($stream.Length / 3) + 1234
                $stream.Write($part, 0, $part.Length)
            } finally {
                $stream.Close()
            }
        }
        Assert ((Hash $local) -eq (Hash $there)) 'the copy differs after a part of it was written again'
        $back = Join-Path $tmp 'large-back.bin'
        Copy-Item -LiteralPath $there -Destination $back
        Assert ((Hash $local) -eq (Hash $back)) 'the copy that came back differs'
        Remove-Item -LiteralPath $local, $back
    }

    Check 'programs that are on the share' {
        if (-not (Is-Windows)) { Skip 'the programs are of Windows' }
        $script = Join-Path $top 'hello.cmd'
        Set-Content -LiteralPath $script -Value '@echo hello from the share' -Encoding ASCII
        $said = & cmd.exe /c $script
        Assert ($LASTEXITCODE -eq 0 -and "$said".Trim() -eq 'hello from the share') "the script said: $said"
        Remove-Item -LiteralPath $script
        # The program stays until the end: Windows keeps a program that ran
        # open for minutes after it ended, and a file that is removed while
        # it is open has its name, and cannot be read, until it is closed.
        New-Item -ItemType Directory -Path $ran | Out-Null
        $program = Join-Path $ran 'whoami.exe'
        Copy-Item -LiteralPath (Join-Path $env:SystemRoot 'System32\whoami.exe') -Destination $program
        $said = & $program
        Assert ($LASTEXITCODE -eq 0 -and "$said".Trim() -ne '') "the program ended with $LASTEXITCODE"
    }

    Check 'git' {
        if (-not (Get-Command git -CommandType Application -ErrorAction SilentlyContinue)) { Skip 'no git on the path' }
        # The files of a share belong to somebody else.
        $program = @(Get-Command git -CommandType Application)[0].Source
        $always = @('-c', 'safe.directory=*', '-c', 'core.autocrlf=false', '-c', 'user.email=test@example.org', '-c', 'user.name=test')
        function Git {
            $said = & $program @always @args
            if ($LASTEXITCODE -ne 0) { throw "git $args ended with $LASTEXITCODE" }
            $said
        }
        $source = Join-Path $tmp 'src'
        Git init -q $source
        foreach ($commit in 1..3) {
            foreach ($i in 1..200) {
                [IO.File]::WriteAllText((Join-Path $source "f$i.txt"), "commit $commit file $i $(Get-Random)`n")
            }
            Git -C $source add -A
            Git -C $source commit -q -m "commit $commit"
        }
        $clone = Join-Path $top 'clone'
        Git clone -q $source $clone
        Git -C $clone fsck --strict
        Assert ((Git -C $clone rev-parse HEAD) -eq (Git -C $source rev-parse HEAD)) 'the clone is at another commit'
        Assert (-not (Git -C $clone status --porcelain)) 'the clone has changes'
        Add-Content -LiteralPath (Join-Path $clone 'f1.txt') -Value 'change'
        Git -C $clone commit -q -a -m 'on the share'
        Assert (@(Git -C $clone log --oneline).Count -eq 4) 'the clone does not have four commits'
    }

    # What the client had in its cache is read from the share again.
    Check 'everything is there when the share is connected again' {
        if (-not $drive) { Skip 'not a share' }
        $file = Join-Path $top 'kept.txt'
        Set-Content -LiteralPath $file -Value 'kept'
        $written = New-Object datetime 2005, 6, 7, 8, 9, 10, ([DateTimeKind]::Utc)
        Set-Content -LiteralPath $file -Stream 'other' -Value 'in the stream'
        & icacls.exe $file /deny '*S-1-1-0:(WDAC)' | Out-Null
        Assert ($LASTEXITCODE -eq 0) "icacls /deny ended with $LASTEXITCODE"
        (Get-Item -LiteralPath $file).LastWriteTimeUtc = $written
        $item = Get-Item -LiteralPath $file
        $item.Attributes = $item.Attributes -bor [IO.FileAttributes]::Hidden
        $before = Tree $top
        Set-Location $env:SystemRoot
        Disconnect-Share
        Connect-Share
        Assert ((Tree $top) -eq $before) 'the files differ'
        $item = Get-Item -LiteralPath $file -Force
        Assert ($item.Attributes -band [IO.FileAttributes]::Hidden) 'the file is not hidden any more'
        Assert ($item.LastWriteTimeUtc -eq $written) "the time of the last write is $($item.LastWriteTimeUtc.ToString('o'))"
        Assert ((Get-Content -LiteralPath $file -Stream 'other' -Force) -eq 'in the stream') 'the stream has other contents'
        $denied = @((Get-Acl -LiteralPath $file).Access | Where-Object { $_.AccessControlType -eq 'Deny' })
        Assert ($denied.Count -eq 1) "the list has $($denied.Count) entries that deny"
    }

    Check 'everything is removed' {
        Remove-Item -LiteralPath $top -Recurse -Force -ErrorAction SilentlyContinue
        if (-not (Test-Path -LiteralPath $top)) { return }
        # A program that ran goes when Windows closes it. Anything else
        # should be gone.
        $left = @(Get-ChildItem -LiteralPath $top -Recurse -Force | Where-Object { -not $_.PSIsContainer } | ForEach-Object { $_.FullName })
        $others = @($left | Where-Object { -not $_.StartsWith($ran) })
        Assert ($others.Count -eq 0) "what could not be removed: $others"
        Assert ($left.Count -gt 0) 'the directories of the checks could not be removed'
        Info "Windows still has open, and the share still has: $left"
    }
} finally {
    Set-Location ([IO.Path]::GetTempPath())
    Remove-Item -LiteralPath $tmp -Recurse -Force -ErrorAction SilentlyContinue
    if ($drive) {
        try { Disconnect-Share } catch { Write-Host $_.Exception.Message }
    }
}

Write-Host "NFS4S3-TEST-DONE: $script:passed passed, $script:failed failed, $script:skipped skipped"
if ($script:failed -gt 0) {
    exit 1
}
