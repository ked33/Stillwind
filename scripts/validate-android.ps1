param(
    [Parameter(Mandatory)][string]$SmokeApk,
    [Parameter(Mandatory)][string]$InstrumentationApk,
    [string]$UpgradeApk,
    [string]$Adb = 'adb',
    [string]$Python = 'python',
    [string]$OutputDirectory,
    [string]$CertificateFile = (Join-Path $PSScriptRoot '..\android-host\signing-certificate.sha256')
)
$ErrorActionPreference = 'Stop'
if (-not $OutputDirectory) { $OutputDirectory = Join-Path $env:TEMP ('Stillwind-android-validation-' + [guid]::NewGuid().ToString('N')) }
$OutputDirectory = [IO.Path]::GetFullPath($OutputDirectory)
[IO.Directory]::CreateDirectory($OutputDirectory) | Out-Null
$package = 'io.github.ked33.stillwind.smoke'
$report = [ordered]@{ schema=1; platform='android'; started=[DateTime]::UtcNow.ToString('o'); status='failed'; checks=@(); output=$OutputDirectory }
function Invoke-Adb([string[]]$Arguments) {
    $text = & $Adb @Arguments 2>&1 | Out-String
    if ($LASTEXITCODE -ne 0) { throw ('ADB command failed: ' + $Arguments[0]) }
    return $text
}
function Metadata([string]$Path) {
    if (-not (Test-Path -LiteralPath $Path -PathType Leaf)) { throw 'APK file is missing' }
    $metadata = & $Python (Join-Path $PSScriptRoot 'apk_metadata.py') $Path
    if ($LASTEXITCODE -ne 0) { throw 'Cannot read APK metadata' }
    return $metadata | ConvertFrom-Json
}
try {
    $connected = & $Adb devices 2>&1
    if ($LASTEXITCODE -ne 0) { throw 'ADB is unavailable' }
    $devices = @($connected | Where-Object { $_ -match '^\S+\s+device$' })
    if ($devices.Count -ne 1) { throw 'Exactly one authorized Android device is required' }
    $api = [int](Invoke-Adb @('shell','getprop','ro.build.version.sdk')).Trim()
    $abi = (Invoke-Adb @('shell','getprop','ro.product.cpu.abi')).Trim()
    if ($api -lt 31 -or $abi -ne 'arm64-v8a') { throw 'Android 12+ ARM64 device required' }
    $base = Metadata $SmokeApk
    $test = Metadata $InstrumentationApk
    if ($base.package -ne $package -or $test.instrumentationTargetPackage -ne $package) { throw 'Refusing APKs that do not target the isolated .smoke application' }
    $certificate = (Get-Content -LiteralPath $CertificateFile -Raw).Trim().ToLowerInvariant()
    if ($certificate -notmatch '^[a-f0-9]{64}$') { throw 'Pinned signing certificate is invalid' }
    $report.api = $api; $report.abi = $abi; $report.versionCode = $base.versionCode
    Invoke-Adb @('install','-r',$SmokeApk) | Out-Null
    Invoke-Adb @('install','-r',$InstrumentationApk) | Out-Null
    $runner = $test.package + '/' + $test.instrumentationName
    $timer = [Diagnostics.Stopwatch]::StartNew()
    $result = Invoke-Adb @('shell','am','instrument','-w','-r','-e','certificateSHA256',$certificate,'-e','class','io.github.ked33.stillwind.StillwindSmokeTest',$runner)
    $timer.Stop()
    [IO.File]::WriteAllText((Join-Path $OutputDirectory 'instrumentation.txt'), $result, [Text.UTF8Encoding]::new($false))
    $failed = $result -match 'FAILURES!!!|INSTRUMENTATION_FAILED|shortMsg=|INSTRUMENTATION_STATUS_CODE: -2'
    $skipped = $result -match 'INSTRUMENTATION_STATUS_CODE: -3|INSTRUMENTATION_STATUS_CODE: -4'
    if ($failed -or $result -notmatch 'OK\s*\(') { throw 'Instrumentation did not complete successfully; see instrumentation.txt' }
    $report.checks += @{ name='native-ui-modules-crud-vpn-lifecycle-and-real-traffic'; status=$(if($skipped){'partial'}else{'passed'}); milliseconds=$timer.ElapsedMilliseconds }
    $goReport = Invoke-Adb @('exec-out','run-as',$package,'cat','files/smoke-cli-report.json')
    [IO.File]::WriteAllText((Join-Path $OutputDirectory 'go-validation.json'),$goReport,[Text.UTF8Encoding]::new($false))
    $go = $goReport | ConvertFrom-Json
    if (-not $go.passed) { throw 'Native Go validation failed' }
    $report.checks += @{ name='go-isolated-validation'; status='passed' }
    $memory = Invoke-Adb @('shell','dumpsys','meminfo',$package)
    [IO.File]::WriteAllText((Join-Path $OutputDirectory 'meminfo.txt'),$memory,[Text.UTF8Encoding]::new($false))
    if ($UpgradeApk) {
        $upgrade = Metadata $UpgradeApk
        if ($upgrade.package -ne $package -or [long]$upgrade.versionCode -le [long]$base.versionCode) { throw 'Upgrade APK must be .smoke with a higher versionCode' }
        $markerBefore = Invoke-Adb @('exec-out','run-as',$package,'cat','files/Stillwind/ui-result.txt')
        Invoke-Adb @('install','-r',$UpgradeApk) | Out-Null
        $markerAfter = Invoke-Adb @('exec-out','run-as',$package,'cat','files/Stillwind/ui-result.txt')
        if ($markerBefore -ne $markerAfter) { throw 'APK upgrade changed application data' }
        Invoke-Adb @('shell','am','start','-W','-n',($package+'/io.github.ked33.stillwind.MainActivity')) | Out-Null
        $report.checks += @{ name='fixed-signature-upgrade-and-data-retention'; status='passed'; versionCode=$upgrade.versionCode }
    } else { $report.checks += @{ name='fixed-signature-upgrade-and-data-retention'; status='skipped'; detail='UpgradeApk was not supplied' } }
    $report.status = if($skipped -or -not $UpgradeApk){'partial'}else{'passed'}
} catch { $report.error = $_.Exception.Message }
finally {
    $report.completed = [DateTime]::UtcNow.ToString('o')
    [IO.File]::WriteAllText((Join-Path $OutputDirectory 'report.json'),($report | ConvertTo-Json -Depth 12),[Text.UTF8Encoding]::new($false))
    Write-Output ('Android validation: ' + $report.status + ' · ' + (Join-Path $OutputDirectory 'report.json'))
}
if ($report.status -eq 'failed') { exit 1 }
