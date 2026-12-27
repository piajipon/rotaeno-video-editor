package main

// 本文件校验仓库里的 CI 配置文件能被正确解析，并且关键字段没写错。
//
// 流水线配置写坏时 GitHub Actions 只会给一句很模糊的报错（甚至静默不触发），
// 先在本地用 yaml 解析器挡一道，成本很低。
// 现在 Windows 和 macOS 都在 GitHub Actions 上打包（原来的 Gitee Go Windows 流水线已删除），
// 两个平台都会出完整版（带 ffmpeg / ffprobe）和精简版（-noffmpeg）两种包。

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// loadYAML 读取并解析一个 yaml 文件
func loadYAML(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取 %s 失败: %s", path, err)
	}
	doc := map[string]any{}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatalf("%s 不是合法的 YAML: %s", path, err)
	}
	return doc
}

// dig 按路径取出嵌套的 map 字段，取不到时返回 nil
func dig(node any, keys ...string) any {
	for _, key := range keys {
		mapping, ok := node.(map[string]any)
		if !ok {
			return nil
		}
		node = mapping[key]
	}
	return node
}

// TestGitHubWorkflowYAML 校验 macOS 的 GitHub Actions 配置
func TestGitHubWorkflowYAML(t *testing.T) {
	path := filepath.Join(".github", "workflows", "build-macos.yml")
	doc := loadYAML(t, path)

	// 触发条件：master 分支 push
	branches := dig(doc, "on", "push", "branches")
	list, ok := branches.([]any)
	if !ok || len(list) == 0 || list[0] != "master" {
		t.Fatalf("push 触发分支应该包含 master：%v", branches)
	}

	jobs := dig(doc, "jobs")
	if jobs == nil {
		t.Fatal("没有配置 jobs")
	}
	job := dig(jobs, "build-macos")
	if job == nil {
		t.Fatal("没有 build-macos 任务")
	}
	// 不要写死 macos-13 / macos-14 这类具体机器的标签：
	// 很多环境不支持（例如 "The configuration 'macos-14-arm64-us-default' is not supported"），
	// 用 macos-latest + build.sh --arch=both 更稳。
	runner, _ := dig(job, "runs-on").(string)
	if runner != "macos-latest" {
		t.Fatalf("runs-on 应该是 macos-latest（避免依赖特定架构的 runner），实际是 %v", runner)
	}
	if dig(job, "strategy") != nil {
		t.Fatal("不需要 matrix：一台 macOS 机器用 --arch=both 就能出两个架构的包")
	}

	// 步骤里必须调用 build.sh 并上传 zip
	stepsRaw, ok := dig(job, "steps").([]any)
	if !ok || len(stepsRaw) == 0 {
		t.Fatal("build-macos 没有 steps")
	}
	allScript := ""
	hasUpload := false
	for _, step := range stepsRaw {
		run, _ := dig(step, "run").(string)
		allScript += run
		if uses, _ := dig(step, "uses").(string); contains(uses, "upload-artifact") {
			hasUpload = true
			// 上传要用 always()，这样某个架构失败时另一个包仍然能下载到
			if condition, _ := dig(step, "if").(string); condition != "always()" {
				t.Fatalf("上传步骤应该用 if: always()，实际是 %v", dig(step, "if"))
			}
		}
	}
	if !hasUpload {
		t.Fatal("没有上传产物的步骤")
	}
	if !contains(allScript, "build.sh --arch=both") {
		t.Fatal("应该用 build.sh --arch=both 一次编出两个架构")
	}
	if !contains(allScript, "chmod +x build.sh") {
		t.Fatal("从 Windows 提交上来时 build.sh 可能会丢可执行位，脚本里应该补 chmod")
	}
	// 编译步骤用 continue-on-error + 末尾兜底失败，避免“半成品却绿色通过”
	if !contains(allScript, "exit 1") {
		t.Fatal("应该有一段在编译失败时把任务标记为失败的兜底逻辑")
	}
}

// TestGitHubWindowsWorkflowYAML 校验 Windows 的 GitHub Actions 配置。
// windows-latest 的镜像自带 mingw 的 gcc，Fyne 的 Windows 端（cgo）可以直接原生编译。
func TestGitHubWindowsWorkflowYAML(t *testing.T) {
	path := filepath.Join(".github", "workflows", "build-windows.yml")
	doc := loadYAML(t, path)

	// 触发条件：master 分支 push
	branches := dig(doc, "on", "push", "branches")
	list, ok := branches.([]any)
	if !ok || len(list) == 0 || list[0] != "master" {
		t.Fatalf("push 触发分支应该包含 master：%v", branches)
	}

	jobs := dig(doc, "jobs")
	if jobs == nil {
		t.Fatal("没有配置 jobs")
	}
	job := dig(jobs, "build-windows")
	if job == nil {
		t.Fatal("没有 build-windows 任务")
	}
	runner, _ := dig(job, "runs-on").(string)
	if runner != "windows-latest" {
		t.Fatalf("runs-on 应该是 windows-latest，实际是 %v", runner)
	}
	if dig(job, "strategy") != nil {
		t.Fatal("不需要 matrix：一个 Windows runner 就能出完整版和精简版两个包")
	}

	stepsRaw, ok := dig(job, "steps").([]any)
	if !ok || len(stepsRaw) == 0 {
		t.Fatal("build-windows 没有 steps")
	}
	allScript := ""
	hasUpload := false
	hasSetupGo := false
	for _, step := range stepsRaw {
		run, _ := dig(step, "run").(string)
		allScript += run
		if uses, _ := dig(step, "uses").(string); contains(uses, "setup-go") {
			hasSetupGo = true
		}
		if uses, _ := dig(step, "uses").(string); contains(uses, "upload-artifact") {
			hasUpload = true
			if condition, _ := dig(step, "if").(string); condition != "always()" {
				t.Fatalf("上传步骤应该用 if: always()，实际是 %v", dig(step, "if"))
			}
			artifactPath, _ := dig(step, "with", "path").(string)
			if artifactPath != "build/*.zip" {
				t.Fatalf("上传的产物应该是 build/*.zip（完整版和精简版都在里面），实际是 %v", artifactPath)
			}
		}
	}
	if !hasSetupGo {
		t.Fatal("没有安装 Go 的步骤（actions/setup-go）")
	}
	// 内联脚本不能用 shell: powershell：GitHub 写出的临时 .ps1 没有 BOM，
	// Windows PowerShell 5.1 会按 ANSI 解码，中文变乱码后直接语法错误。
	for _, step := range stepsRaw {
		if shell, _ := dig(step, "shell").(string); shell == "powershell" {
			t.Fatal("Windows workflow 里不能用 shell: powershell（5.1 读无 BOM 的 UTF-8 脚本会乱码），请用 shell: pwsh")
		}
	}
	if !hasUpload {
		t.Fatal("没有上传产物的步骤")
	}
	// 打包逻辑必须和本地一致：调用 build.ps1（它会出完整版 + 精简版两个 zip）
	if !contains(allScript, "build.ps1") {
		t.Fatal("Windows 流水线应该调用 build.ps1 打包（和本地 build.bat 用同一份脚本）")
	}
	if !contains(allScript, "-ExecutionPolicy Bypass") {
		t.Fatal("应该用 -ExecutionPolicy Bypass 显式运行 build.ps1，避免 runner 的执行策略拦住脚本")
	}
	// Fyne 依赖 cgo：要先确认 gcc 在（没有就装 mingw）
	if !contains(allScript, "gcc") || !contains(allScript, "mingw") {
		t.Fatal("应该检查 gcc 是否可用（没有的话要装 mingw，cgo 编译需要它）")
	}
	// 编译步骤用 continue-on-error + 末尾兜底失败，避免“半成品却绿色通过”
	if !contains(allScript, "exit 1") {
		t.Fatal("应该有一段在编译失败时把任务标记为失败的兜底逻辑")
	}
}

// TestGitHubAndroidWorkflowYAML 校验 Android 的 GitHub Actions 配置。
// Android 在 ubuntu-latest 上打（镜像自带 Android SDK / NDK），用 fyne package -os android 出 APK。
func TestGitHubAndroidWorkflowYAML(t *testing.T) {
	path := filepath.Join(".github", "workflows", "build-android.yml")
	doc := loadYAML(t, path)

	branches := dig(doc, "on", "push", "branches")
	list, ok := branches.([]any)
	if !ok || len(list) == 0 || list[0] != "master" {
		t.Fatalf("push 触发分支应该包含 master：%v", branches)
	}
	job := dig(doc, "jobs", "build-android")
	if job == nil {
		t.Fatal("没有 build-android 任务")
	}
	if runner, _ := dig(job, "runs-on").(string); runner != "ubuntu-latest" {
		t.Fatalf("runs-on 应该是 ubuntu-latest（镜像自带 Android SDK / NDK），实际是 %v", runner)
	}
	stepsRaw, ok := dig(job, "steps").([]any)
	if !ok || len(stepsRaw) == 0 {
		t.Fatal("build-android 没有 steps")
	}
	allScript := ""
	hasUpload, hasSetupGo := false, false
	for _, step := range stepsRaw {
		run, _ := dig(step, "run").(string)
		allScript += run
		if uses, _ := dig(step, "uses").(string); contains(uses, "setup-go") {
			hasSetupGo = true
		}
		if uses, _ := dig(step, "uses").(string); contains(uses, "upload-artifact") {
			hasUpload = true
			if condition, _ := dig(step, "if").(string); condition != "always()" {
				t.Fatalf("上传步骤应该用 if: always()，实际是 %v", dig(step, "if"))
			}
			if artifactPath, _ := dig(step, "with", "path").(string); artifactPath != "build/android/*.apk" {
				t.Fatalf("上传的产物应该是 build/android/*.apk，实际是 %v", artifactPath)
			}
		}
	}
	if !hasSetupGo {
		t.Fatal("没有安装 Go 的步骤（actions/setup-go）")
	}
	if !hasUpload {
		t.Fatal("没有上传产物的步骤")
	}
	// 静态库只有 arm64 一份，所以只打 android/arm64；LDFLAGS 里要带 zimg 和 C++ 运行时
	for _, want := range []string{"fyne package -os android/arm64", "app-id", "ANDROID_NDK_HOME", "-lzimg", "-lpostproc", "-lc++_static", "-lc++abi", "max-page-size=16384", "-lavfilter -lavformat -lavcodec", "libzimg.a", "ffmpeg-android-arm64.tar.gz"} {
		if !contains(allScript, want) {
			t.Fatalf("Android workflow 的脚本里缺少 %q", want)
		}
	}
	if !contains(allScript, "exit 1") {
		t.Fatal("应该有一段在编译失败时把任务标记为失败的兜底逻辑")
	}
}

// TestGitHubIOSWorkflowYAML 校验 iOS 的 GitHub Actions 配置。
// iOS 只能在 macOS 上编（macos-latest 自带 Xcode）。没有 Apple 证书就出未签名的 .app zip；
// 编译环境变量照 Fyne 的 iOS 打包来（GOOS=ios、xcrun 找 iphoneos clang 和 SDK）。
func TestGitHubIOSWorkflowYAML(t *testing.T) {
	path := filepath.Join(".github", "workflows", "build-ios.yml")
	doc := loadYAML(t, path)

	branches := dig(doc, "on", "push", "branches")
	list, ok := branches.([]any)
	if !ok || len(list) == 0 || list[0] != "master" {
		t.Fatalf("push 触发分支应该包含 master：%v", branches)
	}
	job := dig(doc, "jobs", "build-ios")
	if job == nil {
		t.Fatal("没有 build-ios 任务")
	}
	if runner, _ := dig(job, "runs-on").(string); runner != "macos-latest" {
		t.Fatalf("runs-on 应该是 macos-latest（自带 Xcode），实际是 %v", runner)
	}
	stepsRaw, ok := dig(job, "steps").([]any)
	if !ok || len(stepsRaw) == 0 {
		t.Fatal("build-ios 没有 steps")
	}
	allScript := ""
	hasUpload, hasSetupGo := false, false
	for _, step := range stepsRaw {
		run, _ := dig(step, "run").(string)
		allScript += run
		if uses, _ := dig(step, "uses").(string); contains(uses, "setup-go") {
			hasSetupGo = true
		}
		if uses, _ := dig(step, "uses").(string); contains(uses, "upload-artifact") {
			hasUpload = true
			if condition, _ := dig(step, "if").(string); condition != "always()" {
				t.Fatalf("上传步骤应该用 if: always()，实际是 %v", dig(step, "if"))
			}
		}
	}
	if !hasSetupGo {
		t.Fatal("没有安装 Go 的步骤（actions/setup-go）")
	}
	if !hasUpload {
		t.Fatal("没有上传产物的步骤")
	}
	for _, want := range []string{"GOOS=ios", "GOARCH=arm64", "CGO_ENABLED=1", "xcrun --sdk iphoneos", "go build", "Info.plist", "ditto -c -k", "-lzimg", "-lbz2", "-lc++", "-framework VideoToolbox", "-lavfilter -lavformat -lavcodec", "libzimg.a", "ffmpeg-ios-arm64.tar.gz", `export CGO_CFLAGS="$CGO_CFLAGS`, `export CGO_LDFLAGS="$CGO_LDFLAGS`} {
		if !contains(allScript, want) {
			t.Fatalf("iOS workflow 的脚本里缺少 %q", want)
		}
	}
	if !contains(allScript, "exit 1") {
		t.Fatal("应该有一段在编译失败时把任务标记为失败的兜底逻辑")
	}
}

// contains 简单的子串判断（避免为了一个函数引入 strings 之外的依赖）
func contains(text, sub string) bool {
	if len(sub) == 0 || len(text) < len(sub) {
		return false
	}
	for i := 0; i+len(sub) <= len(text); i++ {
		if text[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

// TestBuildScriptPortable 检查 build.sh 在 macOS 自带的 bash（/bin/bash 是 3.2）上不会出事。
//
// 两个都是真实踩过的坑：
//  1. 换行符必须是 LF。CRLF 的脚本在 macOS 上会报
//     "./build.sh: /bin/bash^M: bad interpreter: No such file or directory"。
//  2. 变量后面不能紧跟非 ASCII 字符。老 bash 会把多字节字符当成变量名的一部分，
//     于是 `step "编译 $label（GOARCH=$arch）"` 会报
//     "./build.sh: line 115: label : unbound variable"。
//     正确写法是用大括号界开：`${label}（`。
func TestBuildScriptPortable(t *testing.T) {
	data, err := os.ReadFile("build.sh")
	if err != nil {
		t.Fatalf("读取 build.sh 失败: %s", err)
	}
	if bytes.ContainsRune(data, '\r') {
		t.Fatal("build.sh 里有 CRLF，macOS 上会报 bad interpreter；请保存为 LF")
	}

	// 逐行扫描 $var 后面是不是紧跟着非 ASCII 字符
	namePattern := regexp.MustCompile(`\$[A-Za-z_][A-Za-z0-9_]*`)
	for index, line := range strings.Split(string(data), "\n") {
		for _, loc := range namePattern.FindAllStringIndex(line, -1) {
			next := loc[1]
			if next >= len(line) {
				continue
			}
			if line[next] >= 0x80 {
				t.Fatalf("build.sh 第 %d 行：变量 %s 后面紧跟非 ASCII 字符（%q），"+
					"macOS 的 bash 3.2 会把它们当成变量名的一部分。请改成 ${%s}：\n%s",
					index+1, line[loc[0]:loc[1]], string(line[next:]), line[loc[0]+1:loc[1]], line)
			}
		}
	}
}

// TestPackageFlavors 检查两个打包脚本都会出「带 ffmpeg 工具」和「不带 ffmpeg」两种包。
//
// 需求：所有打包都分两类，本地脚本和远程流水线都一样。
// 预览已经改成直接用系统默认播放器打开，不再需要 ffplay，所以包里也不应该再带它。
func TestPackageFlavors(t *testing.T) {
	ps, err := os.ReadFile("build.ps1")
	if err != nil {
		t.Fatalf("读取 build.ps1 失败: %s", err)
	}
	psText := string(ps)
	for _, want := range []string{"ffprobe.exe", "-noffmpeg", "Rotaeno视频编辑器-windows-x64-v"} {
		if !contains(psText, want) {
			t.Fatalf("build.ps1 里缺少 %q（要出完整版 / 精简版两个 zip）", want)
		}
	}
	if contains(psText, "ffplay") {
		t.Fatal("build.ps1 里不应该再有 ffplay（预览改用系统默认播放器了）")
	}
	sh, err := os.ReadFile("build.sh")
	if err != nil {
		t.Fatalf("读取 build.sh 失败: %s", err)
	}
	shText := string(sh)
	for _, want := range []string{"ffprobe", "-noffmpeg", "for flavor in full lite"} {
		if !contains(shText, want) {
			t.Fatalf("build.sh 里缺少 %q（要出完整版 / 精简版两个 zip）", want)
		}
	}
	if contains(shText, "ffplay") {
		t.Fatal("build.sh 里不应该再有 ffplay（预览改用系统默认播放器了）")
	}
	// Gitee Go 的流水线已经取消，配置目录不应该还在
	if _, err := os.Stat(".workflow"); err == nil {
		t.Fatal("Gitee Go 的 .workflow 目录还在（已改用 GitHub Actions）")
	}
}

// TestVersionSingleSource 版本号只能写在根目录的 VERSION 文件里。
//
// 以前 build.ps1、build.sh、流水线 yml 各写一份，改版本时漏掉一个就会发出
// 文件名和实际内容对不上的包，所以这里把“单一来源”钉死：
// 出包的两个脚本都读 VERSION，自己不许再写死版本号。
func TestVersionSingleSource(t *testing.T) {
	raw, err := os.ReadFile("VERSION")
	if err != nil {
		t.Fatalf("读取 VERSION 失败: %s", err)
	}
	if bytes.ContainsRune(raw, '\r') {
		t.Fatal("VERSION 里有 CRLF，脚本读出来会多一个 \\r；请保存为 LF")
	}
	version := strings.TrimSpace(string(raw))
	if !regexp.MustCompile(`^\d+\.\d+\.\d+$`).MatchString(version) {
		t.Fatalf("VERSION 里的内容不像版本号：%q（应该是 1.0.1 这样）", version)
	}
	// 程序里 //go:embed 的同一份内容要能读到，否则日志里的版本号会是空的
	if strings.TrimSpace(versionText) != version {
		t.Fatalf("程序里嵌入的版本号 %q 和 VERSION 文件 %q 不一致", versionText, version)
	}

	readers := []struct {
		file string
		want string // 必须出现的“读 VERSION”写法
	}{
		{"build.sh", "VERSION_FILE"},
		{"build.ps1", "$versionFile"},
	}
	for _, item := range readers {
		data, err := os.ReadFile(item.file)
		if err != nil {
			t.Fatalf("读取 %s 失败: %s", item.file, err)
		}
		text := string(data)
		if !contains(text, item.want) {
			t.Fatalf("%s 应该从 VERSION 文件读版本号（缺少 %q）", item.file, item.want)
		}
		// 自己写死版本号的样子：VERSION="1.0.0" / $version = '1.0.0'
		// 注意别误伤 VERSION_FILE="…"、GO_VERSION="1.24.0" 这类别的变量
		hardCoded := regexp.MustCompile(`(?im)^\s*\$?version\s*=\s*["']?[0-9]`)
		if loc := hardCoded.FindString(text); loc != "" {
			t.Fatalf("%s 里还写着版本号（%s…），应该改成读 VERSION 文件", item.file, strings.TrimSpace(loc))
		}
	}
}
