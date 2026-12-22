# 编译 / 打包脚本（必须保存为 UTF-8 带 BOM，否则 Windows PowerShell 5.1 会把中文路径读成乱码）
#
# 用法：
#   build.bat                 编译 + 打两种发布包：
#                               完整版   —— 带 ffmpeg.exe / ffprobe.exe
#                               精简版   —— 不带 ffmpeg 工具（文件名带 -noffmpeg）
#   build.bat -NoZip          只编译并把 ffmpeg 复制到输出目录，不打 zip（调试时用，省时间）
#   build.bat -NoFfmpeg       只编译 exe，不复制 ffmpeg（调试用，也不打 zip）
param(
    [switch]$NoFfmpeg,
    [switch]$NoZip
)

$ErrorActionPreference = 'Stop'
$root = $PSScriptRoot

# 版本号统一写在仓库根目录的 VERSION 文件里（只改那一处），
# macOS 的 build.sh 和两条 GitHub Actions 流水线打包时用的也是它。版本号会进 zip 文件名。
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
# 完整版发布包要带两个工具：ffmpeg（转码）、ffprobe（读时间戳）
$ffmpegTools = @('ffmpeg.exe', 'ffprobe.exe')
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
    # 输出目录只保留这两个工具，清掉别的遗留文件
    Get-ChildItem $ffmpegOut -File | Where-Object { $_.Name -notin $ffmpegTools } | Remove-Item -Force
    foreach ($tool in $ffmpegTools) {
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
} else {
    Write-Output '跳过 ffmpeg（-NoFfmpeg，只编译 exe）'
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
# 每次打包都出两个 zip（内容一样，只差有没有 ffmpeg 工具）：
#   Rotaeno视频编辑器-windows-x64-v<版本>.zip           完整版：带 ffmpeg.exe / ffprobe.exe
#   Rotaeno视频编辑器-windows-x64-v<版本>-noffmpeg.zip  精简版：不带 ffmpeg 工具（用户自己的电脑上要有 ffmpeg）
# 发布包不从输出目录直接压，而是在临时目录里摆好“干净的一份”再压，原因：
#   1. 输出目录里会有调试时生成的 rotaeno_editer.log / 启动失败.txt；
#   2. 输出目录里的 config.json 往往带着本机的视频路径（换台电脑就没用了）。
if (-not $NoZip -and -not $NoFfmpeg) {
    Write-Output ''
    Write-Output '正在准备发布包…'

    $stageRoot = Join-Path ([System.IO.Path]::GetTempPath()) 'rotaeno_release'
    $stageFull = Join-Path $stageRoot 'full\Rotaeno视频编辑器'
    $stageLite = Join-Path $stageRoot 'lite\Rotaeno视频编辑器'
    Remove-Item $stageRoot -Recurse -Force -ErrorAction SilentlyContinue
    New-Item -ItemType Directory -Force -Path $stageFull | Out-Null
    New-Item -ItemType Directory -Force -Path $stageLite | Out-Null

    # 两个包共用的文件：exe、使用说明、默认配置
    foreach ($dir in @($stageFull, $stageLite)) {
        Copy-Item $exePath (Join-Path $dir 'Rotaeno视频编辑器.exe') -Force
        if (Test-Path $readmeSource) {
            Copy-Item $readmeSource (Join-Path $dir '使用说明.txt') -Force
        }
        if (Test-Path $configSource) {
            Copy-Item $configSource (Join-Path $dir 'config.json') -Force
        }
    }
    # 完整版：把 ffmpeg / ffprobe 两个工具都放进 ffmpeg 子目录
    New-Item -ItemType Directory -Force -Path (Join-Path $stageFull 'ffmpeg') | Out-Null
    foreach ($tool in $ffmpegTools) {
        $from = Join-Path $ffmpegOut $tool
        if (-not (Test-Path $from)) {
            throw "发布包缺少 $tool，请先不要加 -NoFfmpeg"
        }
        Copy-Item $from (Join-Path $stageFull "ffmpeg\$tool") -Force
    }

    Add-Type -AssemblyName System.IO.Compression.FileSystem
    $zipFull = Join-Path $root "build\Rotaeno视频编辑器-windows-x64-v$version.zip"
    $zipLite = Join-Path $root "build\Rotaeno视频编辑器-windows-x64-v$version-noffmpeg.zip"
    foreach ($zipPath in @($zipFull, $zipLite)) {
        if (Test-Path $zipPath) {
            Remove-Item $zipPath -Force
        }
    }
    # 最后一个是 $true：压缩包里保留一层文件夹名，用户解压后不会散落一地
    [System.IO.Compression.ZipFile]::CreateFromDirectory(
        $stageFull, $zipFull,
        [System.IO.Compression.CompressionLevel]::Optimal,
        $true)
    [System.IO.Compression.ZipFile]::CreateFromDirectory(
        $stageLite, $zipLite,
        [System.IO.Compression.CompressionLevel]::Optimal,
        $true)

    Write-Output ("完整版（带 ffmpeg / ffprobe）: $zipFull（{0} MB）" -f [math]::Round((Get-Item $zipFull).Length / 1MB, 1))
    Write-Output ("精简版（不带 ffmpeg 工具）: $zipLite（{0} MB）" -f [math]::Round((Get-Item $zipLite).Length / 1MB, 1))
    Remove-Item $stageRoot -Recurse -Force -ErrorAction SilentlyContinue
} else {
    Write-Output '跳过打包 zip（-NoZip 或 -NoFfmpeg）'
}
