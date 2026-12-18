param(
    [Parameter(Mandatory)][string]$Executable,
    [string]$CoreExecutable,
    [string]$OutputDirectory,
    [switch]$SkipUI,
    [switch]$SkipInstaller
)
$ErrorActionPreference = 'Stop'
if (-not $OutputDirectory) { $OutputDirectory = Join-Path $env:TEMP ('Stillwind-windows-validation-' + [guid]::NewGuid().ToString('N')) }
$OutputDirectory = [IO.Path]::GetFullPath($OutputDirectory)
[IO.Directory]::CreateDirectory($OutputDirectory) | Out-Null
$bundle = Join-Path $OutputDirectory 'bundle'
$data = Join-Path $bundle 'data'
[IO.Directory]::CreateDirectory($data) | Out-Null
if (-not $CoreExecutable) { $CoreExecutable = Join-Path ([IO.Path]::GetDirectoryName([IO.Path]::GetFullPath($Executable))) 'mihomo.exe' }
$app = Join-Path $bundle 'Stillwind.exe'
Copy-Item -LiteralPath $Executable -Destination $app
Copy-Item -LiteralPath $CoreExecutable -Destination (Join-Path $bundle 'mihomo.exe')
[IO.File]::WriteAllText((Join-Path $bundle '.portable'),'validation',[Text.UTF8Encoding]::new($false))
$report = [ordered]@{schema=1;platform='windows';started=[DateTime]::UtcNow.ToString('o');status='failed';checks=@();samples=@()}
function ProxySnapshot {
    $value = Get-ItemProperty -LiteralPath 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Internet Settings'
    return @{ enabled=$value.ProxyEnable;server=$value.ProxyServer;bypass=$value.ProxyOverride;pac=$value.AutoConfigURL } | ConvertTo-Json -Compress
}
$proxyBefore = ProxySnapshot
$gui = $null
function Find-Control([string]$Name) {
    $condition = [System.Windows.Automation.PropertyCondition]::new([System.Windows.Automation.AutomationElement]::NameProperty,$Name)
    for($i=0;$i -lt 80;$i++) {
        $script:gui.Refresh()
        if($script:gui.MainWindowHandle -ne [IntPtr]::Zero) {
            $root = [System.Windows.Automation.AutomationElement]::FromHandle($script:gui.MainWindowHandle)
            $element = $root.FindFirst([System.Windows.Automation.TreeScope]::Descendants,$condition)
            if($element){return $element}
        }
        Start-Sleep -Milliseconds 250
    }
    throw ('Native accessibility control missing: ' + $Name)
}
function Invoke-Control([string]$Name) {
    $element = Find-Control $Name
    $pattern = $element.GetCurrentPattern([System.Windows.Automation.InvokePattern]::Pattern)
    $pattern.Invoke()
}
try {
    $cliReport = Join-Path $OutputDirectory 'go-validation.json'
    $arguments = @('--validate','--data-dir',('"'+(Join-Path $OutputDirectory 'cli')+'"'),'--validation-output',('"'+$cliReport+'"'))
    $cli = Start-Process -FilePath $app -ArgumentList $arguments -WindowStyle Hidden -PassThru
    if(-not $cli.WaitForExit(120000)){ $cli.Kill(); throw 'CLI validation timed out' }
    if(-not (Test-Path -LiteralPath $cliReport)){throw 'CLI did not produce its JSON report'}
    $go = Get-Content -LiteralPath $cliReport -Raw | ConvertFrom-Json
    if($cli.ExitCode -ne 0 -or -not $go.passed){throw 'Go validation failed; see go-validation.json'}
    $report.checks += @{name='go-crud-modules-migration-core-controller';status='passed'}
    if(-not $SkipUI) {
        Add-Type -AssemblyName UIAutomationClient
        Add-Type -AssemblyName UIAutomationTypes
        $fixture = Join-Path $data 'fixture.yaml'
        [IO.File]::WriteAllText($fixture,"mode: direct`nmixed-port: 0`nallow-lan: false`ntun: {enable: false}`ndns: {enable: false}`nrules: ['MATCH,DIRECT']`n",[Text.UTF8Encoding]::new($false))
        $library = @{Selected=0;Profiles=@(@{ID='smoke-profile';Name='smoke';Path=$fixture})}
        [IO.File]::WriteAllText((Join-Path $data 'profile-library.json'),($library|ConvertTo-Json -Depth 6),[Text.UTF8Encoding]::new($false))
        [IO.File]::WriteAllText((Join-Path $data 'connection-settings.json'),'{}',[Text.UTF8Encoding]::new($false))
        $gui = Start-Process -FilePath $app -WindowStyle Normal -PassThru
        $sampleTimer=[Diagnostics.Stopwatch]::StartNew()
        for($i=0;$i -lt 20;$i++) { Start-Sleep -Milliseconds 250; $gui.Refresh(); if($gui.HasExited){throw 'Native UI exited before validation'}; $report.samples+=@{elapsedMs=$sampleTimer.ElapsedMilliseconds;workingSet=$gui.WorkingSet64;privateBytes=$gui.PrivateMemorySize64;cpuMs=$gui.TotalProcessorTime.TotalMilliseconds} }
        Invoke-Control '复制选中的配置'
        Start-Sleep -Milliseconds 500
        $saved = Get-Content -LiteralPath (Join-Path $data 'profile-library.json') -Raw | ConvertFrom-Json
        if($saved.Profiles.Count -lt 2){throw 'Native profile action did not persist'}
        $report.checks += @{name='native-accessibility-and-profile-crud';status='passed'}
        if(-not $SkipInstaller) {
            $updates=Join-Path $data 'updates';[IO.Directory]::CreateDirectory($updates)|Out-Null
            $archive=Join-Path $updates 'package-smoke.zip'
            Compress-Archive -LiteralPath $app,(Join-Path $bundle 'mihomo.exe') -DestinationPath $archive
            $parts=@($go.version.TrimStart('v').Split('.')|ForEach-Object{[int]$_});$parts[2]++
            $staged=@{Version=($parts -join '.');Package=[IO.Path]::GetFileName($archive);SHA256=('sha256:'+(Get-FileHash -LiteralPath $archive -Algorithm SHA256).Hash.ToLowerInvariant())}
            [IO.File]::WriteAllText((Join-Path $updates 'app-update.json'),($staged|ConvertTo-Json),[Text.UTF8Encoding]::new($false))
            Invoke-Control '应用与核心更新'
            Invoke-Control '安装已下载的应用更新'
            if(-not $gui.WaitForExit(30000)){throw 'Native Quit did not release the application for update'}
            for($i=0;$i -lt 100 -and -not (Test-Path -LiteralPath ($app+'.previous'));$i++){Start-Sleep -Milliseconds 100}
            if(-not (Test-Path -LiteralPath ($app+'.previous')) -or -not (Test-Path -LiteralPath (Join-Path $bundle 'mihomo.exe.previous'))){throw 'Windows update helper did not replace and back up both executables'}
            if((Get-FileHash -LiteralPath $app).Hash -ne (Get-FileHash -LiteralPath $Executable).Hash){throw 'Fixture update changed executable unexpectedly'}
            $report.checks += @{name='actual-installer-helper-in-isolated-portable-bundle';status='passed';detail='Fixture package validates replacement/backup/restart, not release version distribution'}
        } else {$report.checks+=@{name='actual-installer-helper-in-isolated-portable-bundle';status='skipped'}}
    } else {$report.checks+=@{name='native-accessibility-and-profile-crud';status='skipped'}}
    $report.proxyUnchanged = (ProxySnapshot) -eq $proxyBefore
    if(-not $report.proxyUnchanged){throw 'System proxy changed during validation; no automatic restoration was attempted'}
    $report.status = if($SkipUI -or $SkipInstaller){'partial'}else{'passed'}
} catch {$report.error=$_.Exception.Message}
finally {
    # Only processes whose executable is the fresh validation copy are terminated.
    foreach($process in @(Get-Process -Name Stillwind -ErrorAction SilentlyContinue)) {
        try {if($process.Path -eq $app){$process.Kill();$process.WaitForExit(10000)|Out-Null}} catch {}
    }
    $report.completed=[DateTime]::UtcNow.ToString('o')
    $report.proxyUnchanged = (ProxySnapshot) -eq $proxyBefore
    [IO.File]::WriteAllText((Join-Path $OutputDirectory 'report.json'),($report|ConvertTo-Json -Depth 14),[Text.UTF8Encoding]::new($false))
    Write-Output ('Windows validation: '+$report.status+' · '+(Join-Path $OutputDirectory 'report.json'))
}
if($report.status -eq 'failed'){exit 1}
