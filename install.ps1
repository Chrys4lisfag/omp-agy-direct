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

$Target = Join-Path (Join-Path (Resolve-AgentDir) "extensions") "agy-direct"
$Staging = "$Target.new"
if (Test-Path $Staging) { Remove-Item -Recurse -Force $Staging }
New-Item -ItemType Directory -Force -Path $Staging | Out-Null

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
	if (Test-Path $Target) { Remove-Item -Recurse -Force $Target }
	Move-Item $Staging $Target
} catch {
	if (Test-Path $Staging) { Remove-Item -Recurse -Force $Staging }
	throw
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
