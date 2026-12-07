<#
.SYNOPSIS
    净删率门禁（debt-ratio gate）。

.DESCRIPTION
    对应 docs/plan/supervision-architecture-convergence-plan-20261206.md 第 2.2 节。

    收敛期每个 Phase 的硬性要求是 deletions / insertions 不低于阈值，
    全项目终局要求累计 >= 1.0（即这次收敛的净结果是代码变少）。
    若不设门禁，重构会重演 26:1 的增删比：只加不减。

.EXAMPLE
    pwsh scripts/debt-ratio.ps1
    pwsh scripts/debt-ratio.ps1 -Base origin/main -MinRatio 1.0
    pwsh scripts/debt-ratio.ps1 -Path backend/internal/supervision -MinRatio 1.0
#>
[CmdletBinding()]
param(
    # 比较基点。默认 origin/main；不可用时自动回退到 HEAD~1。
    [string]$Base = "origin/main",
    # 要求的最小 删除/新增 比。
    [double]$MinRatio = 0.6,
    # 统计的路径范围（相对仓库根）。
    [string]$Path = "backend",
    # 只看指定 Phase 的路径时可缩小范围，例如 -Path backend/internal/subagentbatch
    [switch]$Quiet
)

$ErrorActionPreference = "Stop"

function Test-GitRev([string]$rev) {
    if ([string]::IsNullOrWhiteSpace($rev)) { return $false }
    git rev-parse --verify --quiet "$rev^{commit}" *> $null
    return ($LASTEXITCODE -eq 0)
}

$resolved = $null
foreach ($candidate in @($Base, "HEAD~1")) {
    if (Test-GitRev $candidate) { $resolved = $candidate; break }
}
if (-not $resolved) {
    Write-Error "无法解析比较基点（尝试过 '$Base' 与 'HEAD~1'）。请确认当前目录是 git 仓库且有提交历史。"
    exit 2
}

$range = "$resolved...HEAD"
$numstat = git diff --numstat $range -- $Path 2>$null
if ($LASTEXITCODE -ne 0) {
    Write-Error "git diff 失败：$range -- $Path"
    exit 2
}

$insertions = 0
$deletions = 0
$files = @()

foreach ($line in $numstat) {
    if ([string]::IsNullOrWhiteSpace($line)) { continue }
    $parts = $line -split "`t"
    if ($parts.Count -lt 3) { continue }
    # 二进制文件显示为 "-"，不计入行数统计。
    if ($parts[0] -eq "-" -or $parts[1] -eq "-") { continue }
    $a = 0; $d = 0
    if (-not [int]::TryParse($parts[0], [ref]$a)) { continue }
    if (-not [int]::TryParse($parts[1], [ref]$d)) { continue }
    $insertions += $a
    $deletions += $d
    $files += [pscustomobject]@{ Added = $a; Deleted = $d; Net = $a - $d; File = $parts[2] }
}

if ($insertions -eq 0 -and $deletions -eq 0) {
    Write-Host "区间 $range 内 $Path 没有任何代码改动。"
    exit 0
}

$ratio = if ($insertions -gt 0) { [math]::Round($deletions / $insertions, 2) } else { [double]::PositiveInfinity }

if (-not $Quiet) {
    Write-Host ""
    Write-Host "净删率报告  区间: $range   范围: $Path"
    Write-Host ("-" * 66)
    Write-Host ("  新增行: {0}" -f $insertions)
    Write-Host ("  删除行: {0}" -f $deletions)
    Write-Host ("  净变化: {0}" -f ($insertions - $deletions))
    Write-Host ("  删除/新增 = {0}   要求 >= {1}" -f $ratio, $MinRatio)
    Write-Host ""

    $top = $files | Sort-Object Net -Descending | Select-Object -First 8
    if ($top) {
        Write-Host "  净增最多的文件（收敛期应尽量为空）:"
        foreach ($f in $top) {
            Write-Host ("    {0,7}  {1}" -f $f.Net, $f.File)
        }
        Write-Host ""
    }
}

if ($ratio -lt $MinRatio) {
    Write-Host "FAIL: 净删率 $ratio < 要求 $MinRatio" -ForegroundColor Red
    Write-Host "     本次改动以新增为主。按收敛文档第 2.1/2.2 节，新增必须伴随等量删除。" -ForegroundColor Red
    exit 1
}

Write-Host "PASS: 净删率 $ratio >= $MinRatio" -ForegroundColor Green
exit 0
