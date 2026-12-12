# Docker CLI checks for sax cm on Windows (roadmap 6.1): the machine is a
# WSL 2 distro, served on named pipes. What the Linux suite (cli-suite.sh)
# can't cover there: the pipe relay (stdin, exit codes, streams), Windows
# paths in bind mounts, ports on Windows' localhost, builds, compose,
# sax cmm and a machine restart.
#   powershell -ExecutionPolicy Bypass -File engine\compat\windows-suite.ps1
# Needs sax.exe, sax-build.exe and docker.exe on PATH with the compose and buildx plugins, and network
# access to Docker Hub. It starts the default machine if it isn't running.
$ErrorActionPreference = 'Continue'
$failures = 0
$work = Join-Path $env:TEMP 'sax-suite'

function Check([string]$name, [scriptblock]$test) {
	try {
		$ok = & $test
	} catch {
		$ok = $false
		Write-Host "     $($_.Exception.Message)"
	}
	if ($ok) {
		Write-Host "ok   $name"
	} else {
		Write-Host "FAIL $name"
		$script:failures++
	}
}

# docker, with its output as text; throws when it fails
function D {
	$out = & docker @args 2>&1 | Out-String
	if ($LASTEXITCODE -ne 0) { throw "docker $($args -join ' '): exit $LASTEXITCODE`n$out" }
	$out.Trim()
}

function Cleanup {
	& docker rm -f sax-suite-web sax-suite-db 2>&1 | Out-Null
	& docker network rm sax-suite-net 2>&1 | Out-Null
	& docker volume rm sax-suite-vol 2>&1 | Out-Null
	& docker rmi -f sax-suite/img sax-suite/img2 2>&1 | Out-Null
	if (Test-Path $work) { Remove-Item -Recurse -Force $work }
}

sax cm machine start | Out-Host
Cleanup
New-Item -ItemType Directory -Force $work, "$work\build", "$work\compose\data" | Out-Null
# (Windows PowerShell 5.1's Set-Content takes its path and value by name here)
sax cm context | Out-Null
& docker pull -q alpine:3.22 | Out-Null
& docker pull -q nginx:alpine | Out-Null

Check 'sax cm context: docker talks to the machine' {
	sax cm context | Out-Null
	(D context show) -like 'sax*' -and (D version --format '{{.Server.Platform.Name}}') -like '*sax engine*'
}
Check 'the endpoint is a named pipe' {
	(D context inspect --format '{{.Endpoints.docker.Host}}') -eq 'npipe:////./pipe/sax-default-docker'
}
Check 'run prints' { (D run --rm alpine:3.22 echo hi) -eq 'hi' }
Check 'exit codes come back' {
	& docker run --rm alpine:3.22 sh -c 'exit 3' 2>&1 | Out-Null
	$LASTEXITCODE -eq 3
}
Check 'stdin reaches the container and ends' {
	$out = 'hello' | & docker run -i --rm alpine:3.22 cat
	"$out".Trim() -eq 'hello'
}
Check '-v C:\...: Windows files read and written in the container' {
	Set-Content -NoNewline -Path "$work\in.txt" -Value 'from windows'
	$out = D run --rm -v "${work}:/w" alpine:3.22 sh -c 'cat /w/in.txt; echo -n from linux > /w/out.txt'
	$out -eq 'from windows' -and (Get-Content -Raw "$work\out.txt") -eq 'from linux'
}
Check '--mount type=bind,readonly with a Windows path' {
	& docker run --rm --mount "type=bind,source=$work,target=/w,readonly" alpine:3.22 touch /w/x 2>&1 | Out-Null
	$LASTEXITCODE -ne 0 -and (D run --rm --mount "type=bind,source=$work,target=/w,readonly" alpine:3.22 cat /w/in.txt) -eq 'from windows'
}
Check '-p: a published port answers on Windows localhost' {
	D run -d --name sax-suite-web -p 18080:80 nginx:alpine | Out-Null
	$code = 0
	foreach ($i in 1..30) {
		try { $code = (Invoke-WebRequest -UseBasicParsing -TimeoutSec 2 http://127.0.0.1:18080).StatusCode; break } catch { Start-Sleep 1 }
	}
	$code -eq 200
}
Check 'exec, logs and cp' {
	(D exec sax-suite-web cat /etc/os-release) -match 'Alpine' -and
	(D logs sax-suite-web) -ne $null -and
	((D cp sax-suite-web:/etc/hostname "$work\hostname.txt") -or $true) -and (Test-Path "$work\hostname.txt")
}
Check 'containers find each other by name' {
	D network create sax-suite-net | Out-Null
	D run -d --name sax-suite-db --network sax-suite-net alpine:3.22 sleep 300 | Out-Null
	(D run --rm --network sax-suite-net alpine:3.22 ping -c1 -W2 sax-suite-db) -match '1 packets received'
}
Check 'volumes keep data between containers' {
	D run --rm -v sax-suite-vol:/v alpine:3.22 sh -c 'echo -n kept > /v/f' | Out-Null
	(D run --rm -v sax-suite-vol:/v alpine:3.22 cat /v/f) -eq 'kept'
}
Set-Content -Path "$work\build\Dockerfile" -Value "FROM alpine:3.22`nCOPY in.txt /in.txt`nRUN test -s /in.txt`nCMD [`"cat`", `"/in.txt`"]"
Copy-Item "$work\in.txt" "$work\build\in.txt"
Check 'docker build from a Windows directory' {
	D build -q -t sax-suite/img "$work\build" | Out-Null
	(D run --rm sax-suite/img) -eq 'from windows'
}
Check 'sax cm build (BuildKit over its pipe)' {
	sax cm build -t sax-suite/img2 "$work\build" 2>&1 | Out-Host
	$LASTEXITCODE -eq 0 -and (D run --rm sax-suite/img2) -eq 'from windows'
}
Set-Content -Path "$work\compose\compose.yaml" -Value "services:`n  app:`n    image: alpine:3.22`n    command: sh -c 'echo -n up > /data/state; sleep 300'`n    volumes:`n      - ./data:/data"
Check 'docker compose: relative bind mounts from a Windows project' {
	Push-Location "$work\compose"
	try {
		D compose -p saxsuite up -d | Out-Null
		$ok = $false
		foreach ($i in 1..20) {
			if ((Test-Path data\state) -and (Get-Content -Raw data\state) -eq 'up') { $ok = $true; break }
			Start-Sleep 1
		}
		D compose -p saxsuite down | Out-Null
		$ok
	} finally { Pop-Location }
}
Check 'sax cmm up and down' {
	Push-Location "$work\compose"
	try {
		Remove-Item -Force data\state -ErrorAction SilentlyContinue
		sax cmm -p saxsuitecmm up -d 2>&1 | Out-Host
		$up = $LASTEXITCODE -eq 0
		$ok = $false
		foreach ($i in 1..20) {
			if ((Test-Path data\state)) { $ok = $true; break }
			Start-Sleep 1
		}
		sax cmm -p saxsuitecmm down 2>&1 | Out-Host
		$up -and $ok -and $LASTEXITCODE -eq 0
	} finally { Pop-Location }
}
Check 'images survive a machine restart' {
	sax cm machine stop | Out-Host
	sax cm machine start | Out-Host
	(D image inspect --format '{{.Id}}' sax-suite/img) -like 'sha256:*'
}

Cleanup
sax cm context default | Out-Null
if ($failures -gt 0) {
	Write-Host "$failures check(s) FAILED"
	exit 1
}
Write-Host 'windows suite passed'
