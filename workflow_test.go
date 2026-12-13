package main

// 本文件校验仓库里的 CI 配置文件能被正确解析，并且关键字段没写错。
//
// 流水线配置写坏时，Gitee Go / GitHub Actions 只会给一句很模糊的报错（甚至静默不触发），
// 先在本地用 yaml 解析器挡一道，成本很低。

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

// TestGiteeWorkflowYAML 校验 Gitee Go 的流水线配置
func TestGiteeWorkflowYAML(t *testing.T) {
	path := filepath.Join(".workflow", "build-windows.yml")
	doc := loadYAML(t, path)

	if name, _ := doc["name"].(string); name != "build-windows" {
		t.Fatalf("流水线标识不对：%v（同仓库内必须唯一，且只能用小写字母/数字/中划线）", doc["name"])
	}
	if display, _ := doc["displayName"].(string); display == "" {
		t.Fatal("缺少 displayName")
	}

	// 触发条件：master 分支 push
	branches := dig(doc, "triggers", "push", "branches", "precise")
	list, ok := branches.([]any)
	if !ok || len(list) == 0 {
		t.Fatalf("没有配置 push 触发的分支：%v", branches)
	}
	if list[0] != "master" {
		t.Fatalf("触发分支应该是 master，实际是 %v", list[0])
	}
	if trigger, _ := dig(doc, "triggers", "trigger").(string); trigger != "auto" {
		t.Fatalf("triggers.trigger 应该是 auto，实际是 %v", dig(doc, "triggers", "trigger"))
	}

	// 阶段与步骤
	// 注意：每个阶段的 name/displayName/strategy/trigger/steps 都直接挂在 stages 的列表项下，
	// 不能再套一层 stage:。套了的话 Gitee Go 会报
	// “[配置结构错误] 位置: stages[0].steps - stages[0] 的 steps 配置缺失或格式错误”。
	stages, ok := dig(doc, "stages").([]any)
	if !ok || len(stages) == 0 {
		t.Fatal("没有配置 stages")
	}
	stage := stages[0]
	if dig(stage, "stage") != nil {
		t.Fatal("stages 的列表项下不能再套 stage:，name/displayName/steps 要直接写在列表项里")
	}
	if name, _ := dig(stage, "name").(string); name == "" {
		t.Fatal("阶段缺少 name")
	}
	stepList, ok := dig(stage, "steps").([]any)
	if !ok || len(stepList) < 2 {
		t.Fatalf("steps 必须直接放在阶段列表项下，实际取到：%v", dig(stage, "steps"))
	}

	build := stepList[0]
	if step, _ := dig(build, "step").(string); step != "build@gcc" {
		t.Fatalf("第一个任务应该是 build@gcc，实际是 %v", dig(build, "step"))
	}
	commands, _ := dig(build, "commands").(string)
	for _, want := range []string{"CGO_ENABLED=1", "GOOS=windows", "x86_64-w64-mingw32-gcc", "go build"} {
		if !contains(commands, want) {
			t.Fatalf("构建脚本里缺少关键内容 %q", want)
		}
	}
	// 产物路径要和下游“上传制品”的 dependArtifact 对应
	artifactPath := dig(build, "artifacts")
	artifacts, ok := artifactPath.([]any)
	if !ok || len(artifacts) == 0 {
		t.Fatal("构建任务没有声明 artifacts")
	}
	paths, _ := dig(artifacts[0], "path").([]any)
	if len(paths) == 0 || paths[0] != "./dist" {
		t.Fatalf("artifacts.path 不对：%v", dig(artifacts[0], "path"))
	}
	artifactName, _ := dig(artifacts[0], "name").(string)

	publish := stepList[1]
	if step, _ := dig(publish, "step").(string); step != "publish@general_artifacts" {
		t.Fatalf("第二个任务应该是 publish@general_artifacts，实际是 %v", dig(publish, "step"))
	}
	// 同一阶段内的任务默认并行执行，必须显式依赖编译任务，否则上传时产物还没生成
	if depends, _ := dig(publish, "dependsOn").(string); depends != "build_windows_zip" {
		t.Fatalf("上传制品必须依赖编译任务（dependsOn: build_windows_zip），实际是 %v", dig(publish, "dependsOn"))
	}
	if depends, _ := dig(build, "name").(string); depends != "build_windows_zip" {
		t.Fatalf("编译任务的 name 应该和 dependsOn 一致，实际是 %v", dig(build, "name"))
	}
	if depend, _ := dig(publish, "dependArtifact").(string); depend != artifactName {
		t.Fatalf("上传制品依赖的产物名（%v）与构建任务声明的（%v）不一致", depend, artifactName)
	}
	if !contains(commands, `"dist/`) {
		t.Fatal("构建脚本应该把产物放在 dist 目录下（与 artifacts.path 的 ./dist 对应）")
	}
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
		t.Fatal("不需要 matrix：一台 macOS 机器用 --arch=both 就能出两个包")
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

// TestVersionSingleSource 版本号只能写在根目录的 VERSION 文件里。
//
// 以前 build.ps1、build.sh、Gitee 的 yml 各写一份，改版本时漏掉一个就会发出
// 文件名和实际内容对不上的包，所以这里把“单一来源”钉死：
// 三个出包的地方都读 VERSION，自己不许再写死版本号。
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
		{filepath.Join(".workflow", "build-windows.yml"), "< VERSION"},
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
