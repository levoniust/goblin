# Goblin setup for Windows (x64 and ARM). Downloads, installs, and asks to join your network.
& {
  $ErrorActionPreference = 'Stop'
  $ProgressPreference = 'SilentlyContinue'
  [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor 3072
  $url = '@URL@'
  $sums = @{ 'windows-amd64.zip' = '@SUM windows-amd64.zip@'; 'windows-arm64.zip' = '@SUM windows-arm64.zip@' }
  $me = [Security.Principal.WindowsIdentity]::GetCurrent()
  $admin = (New-Object Security.Principal.WindowsPrincipal $me).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
  if (-not $admin) {
    Write-Host 'Windows now asks for permission to install Goblin. Click Yes; the setup goes on in a new window.'
    $who = $me.Name -replace "'", "''"
    $cmd = "`$env:GOBLIN_SETUP_FOR = '$who'; [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor 3072; irm $url | iex"
    $enc = [Convert]::ToBase64String([Text.Encoding]::Unicode.GetBytes($cmd))
    try { Start-Process powershell -Verb RunAs -ArgumentList '-NoProfile', '-NoExit', '-ExecutionPolicy', 'Bypass', '-EncodedCommand', $enc }
    catch { Write-Host 'No permission, so nothing was installed. Type the line again to retry.' -ForegroundColor Yellow }
    return
  }
  if ($env:GOBLIN_SETUP_FOR -and $env:GOBLIN_SETUP_FOR -ne $me.Name) {
    Write-Host "Stopped: you are signed in as $env:GOBLIN_SETUP_FOR, but permission came from $($me.Name)." -ForegroundColor Yellow
    Write-Host 'Goblin would be installed for the wrong account. Sign in to Windows with an administrator account and try again.'
    return
  }
  $tmp = Join-Path $env:TEMP ('goblin-setup-' + [Guid]::NewGuid().ToString('N').Substring(0, 8))
  try {
    if ([Environment]::OSVersion.Version.Build -lt 17763) { throw 'Goblin needs Windows 10 version 1809 or newer.' }
    $cpu = (Get-CimInstance Win32_Processor | Select-Object -First 1).Architecture
    $pkg = switch ($cpu) { 12 { 'windows-arm64.zip' } 9 { 'windows-amd64.zip' } default { throw 'Goblin needs a 64-bit Windows computer.' } }
    if (-not $sums[$pkg]) { throw "the home computer has no $pkg to give" }
    New-Item -ItemType Directory $tmp | Out-Null
    Write-Host "1/3 Downloading Goblin ($pkg)..."
    $zip = Join-Path $tmp $pkg
    Invoke-WebRequest "$url/$pkg" -OutFile $zip -UseBasicParsing
    if ((Get-FileHash $zip -Algorithm SHA256).Hash -ne $sums[$pkg]) { throw 'the download is damaged; type the line again' }
    Expand-Archive $zip (Join-Path $tmp 'f')
    Write-Host '2/3 Installing. If Windows asks about goblinw, click Allow.'
    $out = & powershell -NoProfile -ExecutionPolicy Bypass -File (Join-Path $tmp 'f\install.ps1') 2>&1
    $exe = 'C:\AI\goblin\goblin.exe'
    if (-not (Test-Path $exe) -or -not (Get-ScheduledTask -TaskName 'Goblin host' -ErrorAction SilentlyContinue)) {
      $out | ForEach-Object { Write-Host "  $_" }
      throw 'the installation did not finish (see above). Windows Defender may have removed a file.'
    }
    Write-Host '3/3 Joining your network...'
    $ErrorActionPreference = 'Continue'
    & $exe join $url
  } catch {
    Write-Host "Goblin setup stopped: $($_.Exception.Message)" -ForegroundColor Yellow
  } finally {
    Remove-Item $tmp -Recurse -Force -ErrorAction SilentlyContinue
  }
}
