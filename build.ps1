# 编译 / 打包脚本（必须保存为 UTF-8 带 BOM，否则 Windows PowerShell 5.1 会把中文路径读成乱码）
#
# 用法：
#   build.bat                 编译 + 复制 ffmpeg + 打包成 zip
#   build.bat -NoFfmpeg       只编译 exe，不复制 ffmpeg
#   build.bat -NoZip          编译打包但不生成 zip（调试时用，省时间）
param(
    [switch]$NoFfmpeg,
    [switch]$NoZip
)

$ErrorActionPreference = 'Stop'
$root = $PSScriptRoot

# 版本号统一写在仓库根目录的 VERSION 文件里（只改那一处），
# macOS 的 build.sh 和两条流水线读的也是它。版本号会进 zip 文件名。
$versionFile = Join-Path $root 'VERSION'
if (-not (Test-Path $versionFile)) {
    throw "找不到 $versionFile（版本号统一写在这个文件里，例如 1.0.1）"
}
$version = (Get-Content $versionFile -Raw).Trim()
if ([string]::IsNullOrWhiteSpace($version)) {
    throw "$versionFile 是空的，请在里面写上版本号（例如 1.0.1）"
}
Write-Host "版本号：$version" -ForegroundColor Green

# ---------------------------------------------------------------- 编码自检
# 本文件必须带 BOM：没有 BOM 时 Windows PowerShell 5.1 会按系统 ANSI 代码页解析脚本，
# 脚本里的中文路径全部会变成乱码。下面这段自检就是用来提前发现这种情况的。
$selfPath = $PSCommandPath
$selfBytes = [System.IO.File]::ReadAllBytes($selfPath)
$hasBom = ($selfBytes.Length -ge 3) -and ($selfBytes[0] -eq 0xEF) -and ($selfBytes[1] -eq 0xBB) -and ($selfBytes[2] -eq 0xBF)
if (-not $hasBom) {
    throw 'build.ps1 必须保存为「UTF-8 带 BOM」，否则中文路径会乱码（用记事本另存为 UTF-8 即可）'
}
$selfText = [System.IO.File]::ReadAllText($selfPath)
if ($selfText -notmatch '编译 / 打包脚本') {
    throw 'build.ps1 内容读取异常（编码不对），请确认保存为 UTF-8 带 BOM'
}

# ---------------------------------------------------------------- 检查环境
$go = Get-Command go -ErrorAction SilentlyContinue
if (-not $go) {
    throw '没有找到 go 命令，请先安装 Go 并把它加入 PATH'
}

# ---------------------------------------------------------------- 编译
# ---------------------------------------------------------------- 编译
# 注意这里用 `go build .` 编译整个包，而不是把 .go 文件一个个列出来。
# 一列出来 go 就会忽略文件里的 //go:build 约束，platform_windows.go 和
# platform_darwin.go 会同时参与编译，直接报重复定义。
$outDir = Join-Path $root 'build\windows\Rotaeno视频编辑器'
New-Item -ItemType Directory -Force -Path $outDir | Out-Null
$exePath = Join-Path $outDir 'Rotaeno视频编辑器.exe'

Write-Output '正在编译…'
Push-Location $root
try {
    # 隐去控制台窗口（windowsgui）、去掉调试信息和路径前缀，减小体积
    & go build -trimpath -ldflags '-H=windowsgui -s -w' -o $exePath .
    if ($LASTEXITCODE -ne 0) {
        throw "go build 失败（退出码 $LASTEXITCODE）"
    }
} finally {
    Pop-Location
}
Write-Output "编译完成: $exePath"

# ---------------------------------------------------------------- 复制 ffmpeg
$ffmpegOut = Join-Path $outDir 'ffmpeg'
if (-not $NoFfmpeg) {
    $ffmpegSource = Join-Path $root 'windows\ffmpeg'
    if (-not (Test-Path $ffmpegSource)) {
        $ffmpegSource = Join-Path $root 'ffmpeg'
    }
    if (-not (Test-Path $ffmpegSource)) {
        throw '找不到 ffmpeg 目录（应为 windows\ffmpeg）'
    }
    New-Item -ItemType Directory -Force -Path $ffmpegOut | Out-Null
    # 只留程序真正用到的两个工具，顺手清掉历史遗留的 ffplay.exe（142MB）
    Get-ChildItem $ffmpegOut -File | Where-Object { $_.Name -notin @('ffmpeg.exe', 'ffprobe.exe') } | Remove-Item -Force
    foreach ($tool in @('ffmpeg.exe', 'ffprobe.exe')) {
        $from = Join-Path $ffmpegSource $tool
        if (-not (Test-Path $from)) {
            throw "缺少 $tool"
        }
        Copy-Item $from (Join-Path $ffmpegOut $tool) -Force
    }

    # 校验这份 ffmpeg 够不够用：精简版缺少 crop / hstack / vstack 会导致画面解析失败
    $ffmpegExe = Join-Path $ffmpegOut 'ffmpeg.exe'
    $filters = & $ffmpegExe -hide_banner -filters 2>&1 | Out-String
    foreach ($name in @('crop', 'hstack', 'vstack')) {
        if ($filters -notmatch "\s$name\s") {
            Write-Warning "ffmpeg 缺少滤镜 $name，四角色块解析会失败"
        }
    }
    $encoders = & $ffmpegExe -hide_banner -encoders 2>&1 | Out-String
    if ($encoders -notmatch 'libx264') {
        Write-Warning 'ffmpeg 缺少 libx264 编码器，无法输出视频'
    }
    Write-Output "已复制 ffmpeg: $ffmpegOut"
}

# ---------------------------------------------------------------- 默认配置
# 只在发布目录还没有 config.json 时复制，避免覆盖用户调好的配置
$configSource = Join-Path $root 'config.json'
$configTarget = Join-Path $outDir 'config.json'
if ((Test-Path $configSource) -and -not (Test-Path $configTarget)) {
    Copy-Item $configSource $configTarget
    Write-Output '已复制默认 config.json'
}

# ---------------------------------------------------------------- 使用说明
# 面向普通用户的说明，跟着发布包一起发出去（UTF-8 带 BOM，记事本直接能看）
$readmeSource = Join-Path $root '使用说明.txt'
if (Test-Path $readmeSource) {
    Copy-Item $readmeSource (Join-Path $outDir '使用说明.txt') -Force
    Write-Output '已复制 使用说明.txt'
}

Write-Output ''
Write-Output "可执行文件: $exePath"

# ---------------------------------------------------------------- 打包 zip
# 正式发布用的压缩包。不能直接把发布目录压进去，原因有三个：
#   1. 发布目录里会有调试时生成的 rotaeno_editer.log / 启动失败.txt；
#   2. 发布目录里的 config.json 往往带着本机的视频路径（换台电脑就没用了）；
#   3. 发布目录里的 ffmpeg 目录可能还有用不到的 ffplay.exe（142MB）。
# 所以先在一个临时目录里摆好「干净的一份」，再压它。
if (-not $NoZip) {
    Write-Output ''
    Write-Output '正在准备发布包…'

    $stageRoot = Join-Path ([System.IO.Path]::GetTempPath()) 'rotaeno_release'
    $stageDir = Join-Path $stageRoot 'Rotaeno视频编辑器'
    Remove-Item $stageRoot -Recurse -Force -ErrorAction SilentlyContinue
    New-Item -ItemType Directory -Force -Path (Join-Path $stageDir 'ffmpeg') | Out-Null

    Copy-Item $exePath (Join-Path $stageDir 'Rotaeno视频编辑器.exe') -Force
    if (Test-Path $readmeSource) {
        Copy-Item $readmeSource (Join-Path $stageDir '使用说明.txt') -Force
    }
    foreach ($tool in @('ffmpeg.exe', 'ffprobe.exe')) {
        $from = Join-Path $ffmpegOut $tool
        if (-not (Test-Path $from)) {
            throw "发布包缺少 $tool，请先不要加 -NoFfmpeg"
        }
        Copy-Item $from (Join-Path $stageDir "ffmpeg\$tool") -Force
    }
    # 配置用仓库里的默认值（不含任何本机路径），用户第一次运行就是这套参数
    if (Test-Path $configSource) {
        Copy-Item $configSource (Join-Path $stageDir 'config.json') -Force
    }

    $zipPath = Join-Path $root "build\Rotaeno视频编辑器-v$version.zip"
    if (Test-Path $zipPath) {
        Remove-Item $zipPath -Force
    }
    Add-Type -AssemblyName System.IO.Compression.FileSystem
    # 最后一个是 $true：压缩包里保留一层文件夹名，用户解压后不会散落一地
    [System.IO.Compression.ZipFile]::CreateFromDirectory(
        $stageDir, $zipPath,
        [System.IO.Compression.CompressionLevel]::Optimal,
        $true)

    $zipSize = [math]::Round((Get-Item $zipPath).Length / 1MB, 1)
    Write-Output "压缩包: $zipPath（$zipSize MB）"
    Remove-Item $stageRoot -Recurse -Force -ErrorAction SilentlyContinue
}
