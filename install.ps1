# Installs (or updates) the agy-direct oh-my-pi extension.
#
#   irm https://raw.githubusercontent.com/Chrys4lisfag/omp-agy-direct/main/install.ps1 | iex
#   ./install.ps1 [-AgentDir <dir>]        # from a clone: copies ./extension
#
# Target: <agent dir>\extensions\agy-direct, where <agent dir> is -AgentDir,
# else $env:AGY_DIRECT_AGENT_DIR, else $env:PI_CODING_AGENT_DIR, else
# $HOME\.omp\agent (the omp default).
param([string]$AgentDir = "")

$ErrorActionPreference = "Stop"
$ProgressPreference = "SilentlyContinue"

$Repo = "Chrys4lisfag/omp-agy-direct"
$Ref = if ($env:AGY_DIRECT_REF) { $env:AGY_DIRECT_REF } else { "main" }
$MinOmp = [version]"19.2.1"
$Files = @("package.json", "index.ts", "constants.ts", "models.ts", "oauth.ts", "relay.ts", "transport.ts", "usage.ts")

function Resolve-AgentDir {
	if ($AgentDir) { return $AgentDir }
	if ($env:AGY_DIRECT_AGENT_DIR) { return $env:AGY_DIRECT_AGENT_DIR }
	if ($env:PI_CODING_AGENT_DIR) { return $env:PI_CODING_AGENT_DIR }
	$configDir = if ($env:PI_CONFIG_DIR) { $env:PI_CONFIG_DIR } else { ".omp" }
	return Join-Path (Join-Path $HOME $configDir) "agent"
}

# Run from a clone (./install.ps1) or piped into iex (no script path).
$ScriptDir = if ($PSCommandPath) { Split-Path -Parent $PSCommandPath } else { $null }
$LocalSource = if ($ScriptDir) { Join-Path $ScriptDir "extension" } else { $null }
$UseLocal = $LocalSource -and (Test-Path (Join-Path $LocalSource "index.ts"))

$AgentRoot = Resolve-AgentDir
$Target = Join-Path (Join-Path $AgentRoot "extensions") "agy-direct"
# Staging and the previous version live outside extensions\: omp loads every
# folder in there, so a leftover copy would register the provider twice.
$Work = Join-Path $AgentRoot ".agy-direct-install"
$Staging = Join-Path $Work "new"
$Backup = Join-Path $Work ("previous-" + (Get-Date -Format "yyyyMMdd-HHmmss"))
# Left behind by an interrupted run of the earlier installer.
$LegacyStaging = "$Target.new"
if (Test-Path -LiteralPath $LegacyStaging) { Remove-Item -Recurse -Force -LiteralPath $LegacyStaging }
if (Test-Path -LiteralPath $Staging) { Remove-Item -Recurse -Force -LiteralPath $Staging }
New-Item -ItemType Directory -Force -Path $Staging | Out-Null

# Replaces the installed files one by one instead of deleting the folder, so a
# file held open by another program (editor, antivirus, a terminal whose
# working directory is the folder) leaves the old version complete instead of
# half deleted. Old files move to $Backup first; any failure moves them back.
function Install-Files {
	New-Item -ItemType Directory -Force -Path $Target, $Backup | Out-Null
	$movedOut = @()
	$movedIn = @()
	try {
		foreach ($item in Get-ChildItem -Force -LiteralPath $Target) {
			Move-Item -LiteralPath $item.FullName -Destination (Join-Path $Backup $item.Name)
			$movedOut += $item.Name
		}
		foreach ($file in $Files) {
			Move-Item -LiteralPath (Join-Path $Staging $file) -Destination (Join-Path $Target $file)
			$movedIn += $file
		}
	} catch {
		$cause = $_.Exception.Message
		foreach ($name in $movedIn) { Remove-Item -Force -LiteralPath (Join-Path $Target $name) -ErrorAction SilentlyContinue }
		foreach ($name in $movedOut) { Move-Item -LiteralPath (Join-Path $Backup $name) -Destination (Join-Path $Target $name) -ErrorAction SilentlyContinue }
		# A file that could not be moved back is still in the backup; keep it.
		if (-not (Get-ChildItem -Force -LiteralPath $Backup -ErrorAction SilentlyContinue)) { Remove-Item -Force -LiteralPath $Backup -ErrorAction SilentlyContinue }
		throw "Could not replace the installed extension: $cause`nThe previous version is still in place. Close programs using files in $Target (editors, terminals opened in that folder) and run the installer again."
	}
	if (-not (Get-ChildItem -Force -LiteralPath $Backup)) { Remove-Item -Force -LiteralPath $Backup }
	# Keep only the newest previous version.
	Get-ChildItem -Directory -LiteralPath $Work -Filter "previous-*" | Sort-Object Name -Descending | Select-Object -Skip 1 |
		Remove-Item -Recurse -Force -ErrorAction SilentlyContinue
}

try {
	if ($UseLocal) {
		Write-Host "Copying extension from $LocalSource"
		foreach ($file in $Files) {
			Copy-Item -Force (Join-Path $LocalSource $file) (Join-Path $Staging $file)
		}
	} else {
		[Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
		$base = "https://raw.githubusercontent.com/$Repo/$Ref/extension"
		Write-Host "Downloading extension from $base"
		foreach ($file in $Files) {
			Invoke-WebRequest -UseBasicParsing -Uri "$base/$file" -OutFile (Join-Path $Staging $file)
		}
	}
	Install-Files
} finally {
	Remove-Item -Recurse -Force -LiteralPath $Staging -ErrorAction SilentlyContinue
}
Write-Host "Installed agy-direct into $Target" -ForegroundColor Green

$omp = Get-Command omp -ErrorAction SilentlyContinue
if (-not $omp) {
	Write-Warning "omp is not on PATH. Install oh-my-pi $MinOmp or newer: https://github.com/can1357/oh-my-pi"
} else {
	$versionText = (& $omp.Source --version 2>$null | Out-String).Trim()
	$match = [regex]::Match($versionText, "\d+\.\d+\.\d+")
	if ($match.Success) {
		Write-Host "Found omp $($match.Value) at $($omp.Source)"
		if ([version]$match.Value -lt $MinOmp) {
			Write-Warning "omp $($match.Value) is older than $MinOmp; run 'omp update' first."
		}
	} else {
		Write-Warning "Could not read the omp version ('$versionText')."
	}
}

Write-Host ""
Write-Host "Next steps:"
Write-Host "  1. Restart omp (quit every running omp session)."
Write-Host "  2. Type /login and pick 'Antigravity direct (Gemini, Claude, GPT-OSS)'."
Write-Host "  3. Open the link, sign in with Google, copy the code shown and paste it into omp."
Write-Host "  4. Pick a model with /model (e.g. agy-direct/gemini-4-neon)."
Write-Host "The relay (agynative) is downloaded on first use into ~\.omp\agy-direct\bin."
