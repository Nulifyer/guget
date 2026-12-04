#Requires -Version 5.1
# ASCII without a BOM on purpose: `irm ... | iex` reads a BOM as part of the
# first command ("The term '#Requires' is not recognized").
#
# Installs the latest stable guget release:
#   irm https://raw.githubusercontent.com/nulifyer/guget/main/.scripts/install.ps1 | iex
# The newest release, pre-releases included:
#   $env:GUGET_PRERELEASE = '1'; irm .../install.ps1 | iex
#   & ([scriptblock]::Create((irm .../install.ps1))) -Prerelease
#
# The guget agent skill (skills/guget in the repository, at the installed
# release's tag) is updated wherever a copy already exists in
# ~\.agents\skills or ~\.claude\skills. When ~\.agents exists without one, the
# installer asks before adding it. GUGET_SKILL=1 (or -Skill) adds it without
# asking; GUGET_SKILL=0 (or -NoSkill) leaves skills alone.
param([switch]$Prerelease, [switch]$Skill, [switch]$NoSkill)
$ErrorActionPreference = "Stop"

if ($env:GUGET_PRERELEASE -and $env:GUGET_PRERELEASE -notin @('0', 'false')) { $Prerelease = $true }
$SkillMode = 'ask'
if ($env:GUGET_SKILL) { $SkillMode = if ($env:GUGET_SKILL -in @('0', 'false', 'no')) { 'no' } else { 'yes' } }
if ($Skill) { $SkillMode = 'yes' }
if ($NoSkill) { $SkillMode = 'no' }

$Repo       = "nulifyer/guget"
$InstallDir = if ($env:GUGET_INSTALL) { $env:GUGET_INSTALL } else { "$env:LOCALAPPDATA\Programs\guget" }

# Adds $Dir to the user PATH unless an entry already points there. Works on
# the raw registry value so entries such as %USERPROFILE%\bin stay unexpanded,
# and keeps the value's type (REG_EXPAND_SZ). [Environment]::SetEnvironmentVariable
# would expand every entry and save the result as REG_SZ.
function Add-GugetUserPath([string]$Dir) {
    $Key = [Microsoft.Win32.Registry]::CurrentUser.OpenSubKey('Environment', $true)
    try {
        $Raw = [string]$Key.GetValue('Path', '', [Microsoft.Win32.RegistryValueOptions]::DoNotExpandEnvironmentNames)
        $Entries = @($Raw -split ';' | Where-Object { $_ })
        foreach ($Entry in $Entries) {
            if ([Environment]::ExpandEnvironmentVariables($Entry).TrimEnd('\') -eq $Dir.TrimEnd('\')) { return $false }
        }
        $Kind = if ($Key.GetValueNames() -contains 'Path') { $Key.GetValueKind('Path') } else { [Microsoft.Win32.RegistryValueKind]::ExpandString }
        $Key.SetValue('Path', (($Entries + $Dir) -join ';'), $Kind)
    } finally {
        $Key.Close()
    }
    # Setting and clearing a variable through .NET broadcasts WM_SETTINGCHANGE,
    # so Explorer and programs started from it pick up the new PATH.
    [Environment]::SetEnvironmentVariable('GUGET_PATH_REFRESH', '1', 'User')
    [Environment]::SetEnvironmentVariable('GUGET_PATH_REFRESH', $null, 'User')
    return $true
}

# --- Arch detection ---
$Arch = if (
    [System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture -eq
    [System.Runtime.InteropServices.Architecture]::Arm64
) { "arm64" } else { "amd64" }

# --- Fetch the release tag ---
# releases/latest is the newest stable release. The release list starts with
# the newest release of any kind, pre-releases included.
if ($Prerelease) {
    Write-Host "Fetching the newest release, pre-releases included..."
    $Releases = Invoke-RestMethod "https://api.github.com/repos/$Repo/releases?per_page=1"
    # Windows PowerShell 5.1 can pass the JSON array through as one object.
    $Release = @($Releases | ForEach-Object { $_ })[0]
} else {
    Write-Host "Fetching latest release..."
    $Release = Invoke-RestMethod "https://api.github.com/repos/$Repo/releases/latest"
}
if (-not $Release -or -not $Release.tag_name) {
    throw "Could not determine the release to install"
}
$Tag     = $Release.tag_name                  # e.g. "v0.1.0"  (used in the URL)
$Version = $Tag -replace '^v', ''             # e.g.  "0.1.0"  (used in the filename)

Write-Host "Installing guget $Tag (windows/$Arch)..."

# --- Download and extract ---
$Filename = "guget_${Version}_windows_${Arch}.zip"
$Url      = "https://github.com/$Repo/releases/download/$Tag/$Filename"

$Tmp = Join-Path $env:TEMP ([System.Guid]::NewGuid().ToString())
New-Item -ItemType Directory -Path $Tmp | Out-Null

try {
    $ZipPath      = Join-Path $Tmp $Filename
    $ChecksumUrl  = "https://github.com/$Repo/releases/download/$Tag/checksums.txt"
    $ChecksumPath = Join-Path $Tmp "checksums.txt"

    Invoke-WebRequest -Uri $Url -OutFile $ZipPath -UseBasicParsing
    Invoke-WebRequest -Uri $ChecksumUrl -OutFile $ChecksumPath -UseBasicParsing

    # --- Verify checksum ---
    $Expected = (Get-Content $ChecksumPath | Where-Object { $_ -match $Filename }) -replace '\s+.*$', ''
    if (-not $Expected) {
        throw "Checksum not found for $Filename"
    }
    $Actual = (Get-FileHash -Path $ZipPath -Algorithm SHA256).Hash.ToLower()
    if ($Actual -ne $Expected) {
        throw "Checksum mismatch`n  expected: $Expected`n  actual:   $Actual"
    }
    Write-Host "Checksum verified."

    Expand-Archive -Path $ZipPath -DestinationPath $Tmp

    # --- Install binary ---
    New-Item -ItemType Directory -Force -Path $InstallDir | Out-Null
    Copy-Item (Join-Path $Tmp "guget.exe") (Join-Path $InstallDir "guget.exe") -Force

    # --- Add to user PATH if needed ---
    if (Add-GugetUserPath $InstallDir) {
        Write-Host "Added $InstallDir to your PATH."
    }

    # Make guget usable in the current session too, keeping its other PATH entries.
    if (($env:PATH -split ';') -notcontains $InstallDir) {
        $env:PATH = "$env:PATH;$InstallDir"
    }

    Write-Host "Installed to $InstallDir\guget.exe"

    # --- Agent skill ---
    # The skill comes from the repository at the installed tag, so it matches
    # this binary. Copies that are links belong to someone else (a checkout, a
    # system package) and are left alone. Releases older than the skill have none.
    if ($SkillMode -ne 'no') {
        $SkillFiles    = @('SKILL.md', 'agents/openai.yaml')
        $SkillUrl      = "https://raw.githubusercontent.com/$Repo/$Tag/skills/guget"
        $SkillUpdate   = @()
        $SkillSeen     = @()
        $SkillExisting = $false
        foreach ($SkillRoot in @((Join-Path $HOME '.agents\skills'), (Join-Path $HOME '.claude\skills'))) {
            $SkillDir  = Join-Path $SkillRoot 'guget'
            $SkillItem = Get-Item -LiteralPath $SkillDir -Force -ErrorAction SilentlyContinue
            if (-not $SkillItem) { continue }
            $SkillIsLink = [bool]($SkillItem.Attributes -band [IO.FileAttributes]::ReparsePoint)
            if ($SkillIsLink -or (Test-Path -LiteralPath (Join-Path $SkillDir 'SKILL.md'))) {
                $SkillExisting = $true
                # ~\.claude\skills is often a link to ~\.agents\skills, which
                # reaches the same folder twice; update it once.
                $SkillKey  = $SkillDir
                $SkillRootItem = Get-Item -LiteralPath $SkillRoot -Force -ErrorAction SilentlyContinue
                if ($SkillRootItem -and ($SkillRootItem.Attributes -band [IO.FileAttributes]::ReparsePoint) -and $SkillRootItem.Target) {
                    $SkillRootTarget = @($SkillRootItem.Target)[0]
                    if (-not [IO.Path]::IsPathRooted($SkillRootTarget)) { $SkillRootTarget = Join-Path (Split-Path $SkillRoot) $SkillRootTarget }
                    $SkillKey = Join-Path ([IO.Path]::GetFullPath($SkillRootTarget)) 'guget'
                }
                if (-not $SkillIsLink -and $SkillSeen -notcontains $SkillKey) {
                    $SkillUpdate += $SkillDir
                    $SkillSeen   += $SkillKey
                }
            }
        }
        $SkillNew  = $null
        $AgentsDir = Join-Path $HOME '.agents'
        if (-not $SkillExisting) {
            $SkillTarget = Join-Path $AgentsDir 'skills\guget'
            if ($SkillMode -eq 'yes') {
                $SkillNew = $SkillTarget
            } elseif (Test-Path -LiteralPath $AgentsDir -PathType Container) {
                if ([Environment]::UserInteractive -and -not [Console]::IsInputRedirected) {
                    $Answer = Read-Host "Add the guget agent skill to $($SkillTarget)? [Y/n]"
                    if ($Answer -notmatch '^[nN]') { $SkillNew = $SkillTarget }
                } else {
                    Write-Host "To add the guget agent skill to $SkillTarget, set `$env:GUGET_SKILL = '1' and run the installer again."
                }
            }
        }
        if ($SkillUpdate.Count -gt 0 -or $SkillNew) {
            $SkillStage = Join-Path $Tmp 'skill'
            $SkillFound = $true
            foreach ($SkillFile in $SkillFiles) {
                $SkillDest = Join-Path $SkillStage $SkillFile
                New-Item -ItemType Directory -Force -Path (Split-Path $SkillDest) | Out-Null
                try {
                    Invoke-WebRequest -Uri "$SkillUrl/$SkillFile" -OutFile $SkillDest -UseBasicParsing
                } catch {
                    $SkillFound = $false
                    break
                }
            }
            if ($SkillFound) {
                $SkillTargets = @($SkillUpdate)
                if ($SkillNew) { $SkillTargets += $SkillNew }
                foreach ($SkillDir in $SkillTargets) {
                    foreach ($SkillFile in $SkillFiles) {
                        $SkillDest = Join-Path $SkillDir $SkillFile
                        New-Item -ItemType Directory -Force -Path (Split-Path $SkillDest) | Out-Null
                        Copy-Item -LiteralPath (Join-Path $SkillStage $SkillFile) -Destination $SkillDest -Force
                    }
                    if ($SkillDir -eq $SkillNew) {
                        Write-Host "Added the guget agent skill to $SkillDir"
                    } else {
                        Write-Host "Updated the guget agent skill in $SkillDir"
                    }
                }
            } else {
                Write-Host "guget $Tag has no agent skill to install; skipped it."
            }
        }
    }

    # Report the copy just installed, and say so when PATH runs another one.
    $InstalledExe = [IO.Path]::GetFullPath((Join-Path $InstallDir 'guget.exe'))
    Write-Host "Done! $(& $InstalledExe --version)"
    $PathGuget = Get-Command guget -CommandType Application -ErrorAction SilentlyContinue | Select-Object -First 1
    if ($PathGuget -and [IO.Path]::GetFullPath($PathGuget.Source) -ne $InstalledExe) {
        $PathVersion = try { & $PathGuget.Source --version } catch { 'unknown version' }
        Write-Host "Warning: 'guget' on your PATH is $($PathGuget.Source) ($PathVersion), not the one just installed. Remove it, or put $InstallDir before $(Split-Path $PathGuget.Source) on PATH."
    }
}
finally {
    Remove-Item -Recurse -Force $Tmp -ErrorAction SilentlyContinue
}
