# Go overlays keep both the probes and the optional experiment outside the production build.
param(
    [int]$Count = 1,
    [string]$Pattern = '',
    [switch]$Experiment,
    [switch]$Race
)
$ErrorActionPreference = 'Stop'
$backend = (Resolve-Path (Join-Path $PSScriptRoot '../../../backend')).Path
$scratch = Join-Path ([IO.Path]::GetTempPath()) ('mailbox-audit-' + [guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Path $scratch | Out-Null
$overlay = Join-Path $scratch 'overlay.json'
$copy = Join-Path $scratch 'actor_mailbox.go'
$code = 1
Push-Location $backend
try {
    $targets = @('internal/chat')
    if ($Experiment) {
        if (!$Pattern) { $Pattern = '^TestAudit(WakeLimit|OldWatch|AttentionWrite|SQLite)|^TestMailbox' }
    } else {
        if (!$Pattern) { $Pattern = '^TestAudit' }
        $targets += @('internal/api/runtimeapi', 'cmd/aicli/commands')
    }
    $replace = @{}
    foreach ($target in $targets) {
        $package = Split-Path -Leaf $target
        $test = 'coordination_audit_test.go'
        $replace[(Join-Path $backend "$target/$test")] = Join-Path $PSScriptRoot "testdata/$package/$test"
    }
    $utf8 = [Text.UTF8Encoding]::new($false)
    if ($Experiment) {
        $source = Join-Path $backend 'internal/chat/actor_mailbox.go'
        [IO.File]::WriteAllText($copy, [IO.File]::ReadAllText($source).Replace([string][char]13,''), $utf8)
        # Strip a/backend/internal/chat. The only target is the scratch copy.
        git -C $scratch apply --no-index -p4 (Join-Path $PSScriptRoot 'watcher.patch')
        if ($LASTEXITCODE -ne 0) { throw 'Cannot apply the experiment to the temporary copy.' }
        $replace[$source] = $copy
    }
    [IO.File]::WriteAllText($overlay, (@{Replace=$replace} | ConvertTo-Json), $utf8)
    $flags = @()
    if ($Race) { $flags += '-race' }
    $packages = @($targets | ForEach-Object { "./$_" })
    go test @flags "-count=$Count" "-overlay=$overlay" -p 1 -timeout=5m -v -run $Pattern @packages
    $code = $LASTEXITCODE
}
finally {
    Pop-Location
    foreach ($path in @($copy, $overlay)) {
        if (Test-Path -LiteralPath $path) { Remove-Item -LiteralPath $path }
    }
    [IO.Directory]::Delete($scratch, $false)
}
exit $code
