package utils

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	runewidth "github.com/mattn/go-runewidth"

	"github.com/imroc/req/v3"
	"github.com/oneclickvirt/UnlockTests/executor"
	bnetwork "github.com/oneclickvirt/basics/network"
	dnsresolver "github.com/oneclickvirt/basics/network/resolver"
	networkutils "github.com/oneclickvirt/basics/network/utils"
	"github.com/oneclickvirt/basics/system"
	butils "github.com/oneclickvirt/basics/utils"
	. "github.com/oneclickvirt/defaultset"
	"github.com/oneclickvirt/security/network"
)

var (
	networkCheckFn          = network.NetworkCheck
	dnsConfigureFn          = dnsresolver.Configure
	dnsCurrentStatusFn      = dnsresolver.CurrentStatus
	dnsShutdownFn           = dnsresolver.Shutdown
	dnsBootstrapReachableFn = dnsresolver.BootstrapReachable
)

var captureOutputSanitizer struct {
	sync.RWMutex
	fn func(string) string
}

// SetOutputSanitizer installs the boundary applied to complete stdout/stderr
// lines before CaptureOutput displays or retains them.
func SetOutputSanitizer(fn func(string) string) {
	captureOutputSanitizer.Lock()
	captureOutputSanitizer.fn = fn
	captureOutputSanitizer.Unlock()
}

func currentOutputSanitizer() func(string) string {
	captureOutputSanitizer.RLock()
	defer captureOutputSanitizer.RUnlock()
	return captureOutputSanitizer.fn
}

// IsNonInteractive reports whether goecs should avoid prompts and blocking
// terminal waits. The lower-case env var matches goecs.sh documentation.
func IsNonInteractive() bool {
	return strings.EqualFold(os.Getenv("noninteractive"), "true") ||
		strings.EqualFold(os.Getenv("NONINTERACTIVE"), "true") ||
		strings.EqualFold(os.Getenv("CI"), "true")
}

// IsAndroid 检测当前是否在 Android (Termux) 环境下运行
func IsAndroid() bool {
	// Termux 会设置 TERMUX_VERSION 或 PREFIX 环境变量
	if os.Getenv("TERMUX_VERSION") != "" {
		return true
	}
	if prefix := os.Getenv("PREFIX"); strings.Contains(prefix, "termux") {
		return true
	}
	// Android 系统标志文件
	if _, err := os.Stat("/system/build.prop"); err == nil {
		return true
	}
	// ANDROID_ROOT 环境变量 (Android 系统设置为 /system)
	if os.Getenv("ANDROID_ROOT") != "" {
		return true
	}
	return false
}

// androidDNSServers 是用于修复 Android/Termux 下 DNS 问题的备用服务器列表
var androidDNSServers = []string{
	"nameserver 8.8.8.8",
	"nameserver 8.8.4.4",
	"nameserver 1.1.1.1",
	"nameserver 223.5.5.5",
}

// CheckAndFixAndroidDNS 检测并尝试修复 Android Termux 下的 DNS 解析问题。
// 仅在检测到 Android 环境下调用。不出现问题时无任何输出。
// language: "zh" 或 "en"
func CheckAndFixAndroidDNS(language string) {
	if !IsAndroid() {
		return
	}
	resolvPath := "/etc/resolv.conf"
	hasValidDNS := false
	if data, err := os.ReadFile(resolvPath); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "nameserver") && len(strings.Fields(line)) >= 2 {
				hasValidDNS = true
				break
			}
		}
	}
	if hasValidDNS {
		// DNS 配置正常，无需处理
		return
	}
	// /etc/resolv.conf 缺失或无有效 nameserver，尝试自动创建
	content := strings.Join(androidDNSServers, "\n") + "\n"
	err := os.WriteFile(resolvPath, []byte(content), 0644)
	if err != nil {
		// 写入失败（权限不足），给出双语提示和修复建议
		fmt.Println("-----------------------------------------------------")
		fmt.Println("[Android/Termux] 检测到 DNS 解析配置缺失！")
		fmt.Println("这将导致依赖系统 DNS 的测试项目无法正常运行。")
		fmt.Println("解决方案（推荐）：")
		fmt.Println("  通过 Magisk / KernelSU 刷入以下模块后重启手机：")
		fmt.Println("  https://github.com/weigui404/resolv.conf")
		fmt.Println("解决方案（临时）：")
		fmt.Println("  以 root 身份执行: echo 'nameserver 8.8.8.8' > /etc/resolv.conf")
		fmt.Println("-----------------------------------------------------")
		fmt.Println("[Android/Termux] DNS resolver config is missing!")
		fmt.Println("This will cause DNS-dependent tests to fail.")
		fmt.Println("Fix (recommended):")
		fmt.Println("  Flash the following module via Magisk / KernelSU and reboot:")
		fmt.Println("  https://github.com/weigui404/resolv.conf")
		fmt.Println("Fix (temporary):")
		fmt.Println("  Run as root: echo 'nameserver 8.8.8.8' > /etc/resolv.conf")
		fmt.Println("-----------------------------------------------------")
	} else {
		// 写入成功
		if language == "zh" {
			fmt.Println("[Android/Termux] DNS 配置缺失，已自动写入 /etc/resolv.conf，DNS 解析已恢复。")
		} else {
			fmt.Println("[Android/Termux] DNS config was missing; auto-written to /etc/resolv.conf, DNS resolution restored.")
		}
	}
}

// 获取本程序本日及总执行的统计信息
type StatsResponse struct {
	Counter   string `json:"counter"`
	Action    string `json:"action"`
	Total     int    `json:"total"`
	Daily     int    `json:"daily"`
	Date      string `json:"date"`
	Timestamp string `json:"timestamp"`
}

// 获取最新的Github的仓库中的版本
type GitHubRelease struct {
	TagName string `json:"tag_name"`
}

// PrintCenteredTitle 根据指定的宽度打印居中标题
func PrintCenteredTitle(title string, width int) {
	// 使用显示宽度（CJK 字符占2列）计算填充量
	titleLength := runewidth.StringWidth(title)
	totalPadding := width - titleLength
	if totalPadding < 0 {
		totalPadding = 0
	}
	padding := totalPadding / 2
	paddingStr := strings.Repeat("-", padding)
	fmt.Println(paddingStr + title + paddingStr + strings.Repeat("-", totalPadding%2))
}

// PrintHead 根据语言打印头部信息
func PrintHead(language string, width int, ecsVersion string) {
	if language == "zh" {
		PrintCenteredTitle("VPS融合怪测试", width)
		fmt.Printf("版本：%s\n", ecsVersion)
		fmt.Println("测评频道: https://t.me/+UHVoo2U4VyA5NTQ1\n" +
			"Go项目地址：https://github.com/oneclickvirt/ecs\n" +
			"Shell项目地址：https://github.com/spiritLHLS/ecs")
	} else {
		PrintCenteredTitle("VPS Fusion Monster Test", width)
		fmt.Printf("Version: %s\n", ecsVersion)
		fmt.Println("Review Channel: https://t.me/+UHVoo2U4VyA5NTQ1\n" +
			"Go Project: https://github.com/oneclickvirt/ecs\n" +
			"Shell Project: https://github.com/spiritLHLS/ecs")
	}
}

func CheckChina(enableLogger bool, language string) bool {
	return CheckChinaWithNetwork(enableLogger, language, "")
}

// CheckChinaWithNetwork keeps the geolocation request on the same address
// family as a selected speed test. This avoids AAAA-first DNS responses making
// an IPv4 benchmark choose the IPv6 address's regional profile on dual-stack
// hosts. Automatic mode intentionally preserves the historical behavior.
func CheckChinaWithNetwork(enableLogger bool, language, network string) bool {
	if enableLogger {
		InitLogger()
		defer Logger.Sync()
	}
	var selectChina bool
	client := chinaIPInfoClient(network)
	client.R().
		SetRetryCount(2).
		SetRetryBackoffInterval(1*time.Second, 3*time.Second).
		SetRetryFixedInterval(2 * time.Second)
	ipapiURL := "https://ipapi.co/json"
	ipapiResp, err := client.R().Get(ipapiURL)
	if err != nil {
		if enableLogger {
			Logger.Info("Failed to get IP info: " + err.Error())
		}
		return false
	}
	defer ipapiResp.Body.Close()
	ipapiBody, err := ipapiResp.ToString()
	if err != nil {
		if enableLogger {
			Logger.Info("Failed to read IP info response: " + err.Error())
		}
		return false
	}
	isInChina := strings.Contains(ipapiBody, "China")
	if isInChina {
		var input string
		if language == "zh" {
			fmt.Println("根据 ipapi.co 提供的信息，当前IP可能在中国")
		} else {
			fmt.Println("According to ipapi.co, this IP may be located in China")
		}
		if IsNonInteractive() {
			if language == "zh" {
				fmt.Println("非交互模式下默认不使用中国专项测试")
			} else {
				fmt.Println("Non-interactive mode: China-specific test is disabled by default")
			}
			return false
		}
		if language == "zh" {
			fmt.Print("是否选用中国专项测试(无平台解锁测试，有三网Ping值测试)? ([y]/n) ")
		} else {
			fmt.Print("Use China-specific test (no platform unlock test, includes 3-network ping test)? ([y]/n) ")
		}
		fmt.Scanln(&input)
		switch strings.ToLower(input) {
		case "yes", "y":
			if language == "zh" {
				fmt.Println("使用中国专项测试")
			} else {
				fmt.Println("Using China-specific test")
			}
			selectChina = true
		case "no", "n":
			if language == "zh" {
				fmt.Println("不使用中国专项测试")
			} else {
				fmt.Println("Not using China-specific test")
			}
		default:
			if language == "zh" {
				fmt.Println("使用中国专项测试")
			} else {
				fmt.Println("Using China-specific test")
			}
			selectChina = true
		}
	}
	return selectChina
}

func chinaIPInfoClient(network string) *req.Client {
	client := req.C().SetTimeout(6 * time.Second)
	network, err := networkutils.NormalizeNetwork(network)
	if err != nil || network == "" {
		return client
	}
	dial, err := networkutils.DialContext(network)
	if err != nil {
		return client
	}
	// A proxy decides the origin-side family itself, so it cannot preserve the
	// selected benchmark family or identify the tested host's public address.
	client.SetProxy(nil)
	client.SetDial(dial)
	return client
}

// OnlyBasicsIpInfo 仅检查和输出IP信息
func OnlyBasicsIpInfo(language string) (string, string, string) {
	ipv4, ipv6, ipInfo, _, err := bnetwork.NetworkCheck("both", false, language)
	if err != nil {
		return "", "", ""
	}
	basicInfo := ipInfo
	if strings.Contains(ipInfo, "IPV4") && strings.Contains(ipInfo, "IPV6") && ipv4 != "" && ipv6 != "" {
		executor.IPV4 = true
		executor.IPV6 = true
	} else if strings.Contains(ipInfo, "IPV4") && ipv4 != "" {
		executor.IPV4 = true
		executor.IPV6 = false
	} else if strings.Contains(ipInfo, "IPV6") && ipv6 != "" {
		executor.IPV6 = true
		executor.IPV4 = false
	}
	basicInfo = strings.ReplaceAll(basicInfo, "\n\n", "\n")
	return ipv4, ipv6, basicInfo
}

// BasicsAndSecurityCheck 执行安全检查
func BasicsAndSecurityCheck(language, nt3CheckType string, securityCheckStatus bool) (string, string, string, string, string) {
	var wgt sync.WaitGroup
	var ipv4, ipv6, ipInfo, securityInfo, systemInfo string
	wgt.Add(1)
	go func() {
		defer wgt.Done()
		defer func() {
			if r := recover(); r != nil {
				fmt.Fprintf(os.Stderr, "[WARN] NetworkCheck panic: %v\n", r)
			}
		}()
		ipv4, ipv6, ipInfo, securityInfo, _ = networkCheckFn("both", securityCheckStatus, language)
		// if err != nil {
		// 	fmt.Println(err.Error())
		// }
	}()
	wgt.Add(1)
	go func() {
		defer wgt.Done()
		defer func() {
			if recover() != nil {
				if language == "zh" {
					systemInfo = "系统基础信息检测失败。\n"
				} else {
					systemInfo = "System information check failed.\n"
				}
			}
		}()
		systemInfo = system.CheckSystemInfo(language)
	}()
	wgt.Wait()
	basicInfo := systemInfo + ipInfo
	if strings.Contains(ipInfo, "IPV4") && strings.Contains(ipInfo, "IPV6") && ipv4 != "" && ipv6 != "" {
		executor.IPV4 = true
		executor.IPV6 = true
		if nt3CheckType == "" {
			nt3CheckType = "ipv4"
		}
	} else if strings.Contains(ipInfo, "IPV4") && ipv4 != "" {
		executor.IPV4 = true
		executor.IPV6 = false
		if nt3CheckType == "" {
			nt3CheckType = "ipv4"
		}
	} else if strings.Contains(ipInfo, "IPV6") && ipv6 != "" {
		executor.IPV6 = true
		executor.IPV4 = false
		if nt3CheckType == "" {
			nt3CheckType = "ipv6"
		}
	}
	if nt3CheckType == "ipv4" && !strings.Contains(ipInfo, "IPV4") && strings.Contains(ipInfo, "IPV6") {
		nt3CheckType = "ipv6"
	} else if nt3CheckType == "ipv6" && !strings.Contains(ipInfo, "IPV6") && strings.Contains(ipInfo, "IPV4") {
		nt3CheckType = "ipv4"
	}
	basicInfo = strings.ReplaceAll(basicInfo, "\n\n", "\n")
	return ipv4, ipv6, basicInfo, securityInfo, nt3CheckType
}

// SecurityInfoCheck runs the legacy security providers after the hardware
// stage. It intentionally returns only the security text: public IP identity
// and basic system information were already collected by the basics stage.
func SecurityInfoCheck(language string) string {
	_, _, _, securityInfo, _ := networkCheckFn("both", true, language)
	return securityInfo
}

// CaptureOutput captures stdout and stderr, mirrors stdout to the active
// terminal, and returns the captured stdout text.
func CaptureOutput(f func()) string {
	return captureOutput(f, true)
}

// CaptureOutputSilent captures stdout and stderr without publishing either
// stream until its caller decides where the completed section belongs. It is
// used by the fully-concurrent suite so the renderer can retain the classic
// section order even when throughput begins immediately.
func CaptureOutputSilent(f func()) string {
	return captureOutput(f, false)
}

func captureOutput(f func(), display bool) (captured string) {
	// 保存旧的 stdout 和 stderr
	oldStdout := os.Stdout
	oldStderr := os.Stderr
	// 创建管道
	stdoutPipeR, stdoutPipeW, err := os.Pipe()
	if err != nil {
		return "Error creating stdout pipe"
	}
	stderrPipeR, stderrPipeW, err := os.Pipe()
	if err != nil {
		stdoutPipeW.Close()
		stdoutPipeR.Close()
		return "Error creating stderr pipe"
	}
	// 替换标准输出和标准错误输出为管道写入端
	os.Stdout = stdoutPipeW
	os.Stderr = stderrPipeW
	// 缓冲区
	var stdoutBuf, stderrBuf bytes.Buffer
	// 并发读取 stdout 和 stderr
	done := make(chan struct{}, 2)
	stdoutBufferWriter := &leadingCellWriter{writer: &stdoutBuf, lineStart: true}
	sanitizer := currentOutputSanitizer()
	go func() {
		writers := []io.Writer{stdoutBufferWriter}
		if display {
			writers = append(writers, &leadingCellWriter{writer: oldStdout, lineStart: true})
		}
		writer := &lineSanitizingWriter{writer: io.MultiWriter(writers...), sanitizer: sanitizer}
		_, _ = io.Copy(writer, stdoutPipeR)
		_ = writer.Flush()
		done <- struct{}{}
	}()
	go func() {
		writers := []io.Writer{&stderrBuf}
		if display {
			writers = append(writers, oldStderr)
		}
		writer := &lineSanitizingWriter{writer: io.MultiWriter(writers...), sanitizer: sanitizer}
		_, _ = io.Copy(writer, stderrPipeR)
		_ = writer.Flush()
		done <- struct{}{}
	}()
	// Always restore both streams, including when a provider panics. No later
	// benchmark may inherit pipes whose readers belonged to this capture.
	defer func() {
		os.Stdout, os.Stderr = oldStdout, oldStderr
		stdoutPipeW.Close()
		stderrPipeW.Close()
		<-done
		<-done
		stdoutPipeR.Close()
		stderrPipeR.Close()
		captured = stdoutBuf.String()
	}()
	f()
	stdoutPipeW.Sync()
	stderrPipeW.Sync()
	time.Sleep(100 * time.Millisecond)
	return
}

type lineSanitizingWriter struct {
	writer    io.Writer
	sanitizer func(string) string
	pending   []byte
}

func (w *lineSanitizingWriter) Write(data []byte) (int, error) {
	w.pending = append(w.pending, data...)
	for {
		newline := bytes.IndexByte(w.pending, '\n')
		if newline < 0 {
			break
		}
		line := append([]byte(nil), w.pending[:newline+1]...)
		w.pending = w.pending[newline+1:]
		if err := w.writeLine(string(line)); err != nil {
			return 0, err
		}
	}
	return len(data), nil
}

func (w *lineSanitizingWriter) Flush() error {
	if len(w.pending) == 0 {
		return nil
	}
	line := string(w.pending)
	w.pending = nil
	return w.writeLine(line)
}

func (w *lineSanitizingWriter) writeLine(line string) (err error) {
	cleaned := line
	if w.sanitizer != nil {
		cleaned = "output unavailable"
		if strings.HasSuffix(line, "\n") {
			cleaned += "\n"
		}
		func() {
			defer func() { _ = recover() }()
			cleaned = w.sanitizer(line)
		}()
	}
	_, err = io.WriteString(w.writer, cleaned)
	return err
}

// leadingCellWriter keeps the compact CLI contract used by the original
// renderer: visible output starts in the second terminal cell. Existing
// indentation is preserved, while top-aligned lines receive one leading
// space. JSON and direct API output do not pass through this writer.
type leadingCellWriter struct {
	writer    io.Writer
	lineStart bool
}

func (w *leadingCellWriter) Write(data []byte) (int, error) {
	if len(data) == 0 {
		return 0, nil
	}
	var transformed bytes.Buffer
	transformed.Grow(len(data) + 8)
	for _, value := range data {
		// Section separators are already width-controlled by PrintCenteredTitle;
		// leave them untouched while reserving the first cell for data rows.
		if w.lineStart && value != '\n' && value != '\r' && value != ' ' && value != '\t' && value != '-' && value != '=' {
			transformed.WriteByte(' ')
		}
		transformed.WriteByte(value)
		switch value {
		case '\n', '\r':
			w.lineStart = true
		default:
			w.lineStart = false
		}
	}
	if _, err := w.writer.Write(transformed.Bytes()); err != nil {
		return 0, err
	}
	return len(data), nil
}

// PrintAndCapture 捕获函数输出的同时打印内容
func PrintAndCapture(f func(), tempOutput, output string) string {
	tempOutput = CaptureOutput(f)
	output += tempOutput
	return output
}

// UploadText 上传文本内容到指定URL
func UploadText(absPath string) (string, string, error) {
	return UploadTextContext(context.Background(), absPath)
}

// MaxPasteUploadBytes is kept in sync with pastebin's public upload endpoint.
// It leaves room for complete GoECS reports while bounding the client-side
// request before an unnecessary network transfer.
const MaxPasteUploadBytes int64 = 80 * 1024

func validatePasteUploadSize(size int64) error {
	if size < 0 || size > MaxPasteUploadBytes {
		return fmt.Errorf("file size exceeds %d KiB limit", MaxPasteUploadBytes/1024)
	}
	return nil
}

// UploadTextContext uploads a result file while honoring cancellation and the
// caller's global deadline.
func UploadTextContext(ctx context.Context, absPath string) (string, string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return "", "", err
	}
	// 打开文件
	file, err := os.Open(absPath)
	if err != nil {
		return "", "", fmt.Errorf("failed to open file: %w", err)
	}
	defer file.Close()
	// 获取文件信息并检查大小
	fileInfo, err := file.Stat()
	if err != nil {
		return "", "", fmt.Errorf("failed to get file info: %w", err)
	}
	if err := validatePasteUploadSize(fileInfo.Size()); err != nil {
		return "", "", err
	}
	content, err := io.ReadAll(io.LimitReader(file, MaxPasteUploadBytes+1))
	if err != nil {
		return "", "", err
	}
	return UploadReportContext(ctx, absPath, content)
}

// UploadReportContext sends the bytes finalized by this run even when another
// run subsequently saves its own report under the same filename.
func UploadReportContext(ctx context.Context, path string, content []byte) (string, string, error) {
	if err := validatePasteUploadSize(int64(len(content))); err != nil {
		return "", "", err
	}
	// Use the canonical TLS endpoint directly.  The legacy HTTP hostname now
	// returns a redirect, which is intentionally not used for authenticated
	// uploads because some clients/proxies will drop Authorization on redirect.
	primaryURL := "https://paste.spiritlhl.net/api/UL/upload"
	token := network.SecurityUploadToken
	client := req.C().SetTimeout(6 * time.Second)
	client.R().
		SetRetryCount(2).
		SetRetryBackoffInterval(1*time.Second, 5*time.Second).
		SetRetryFixedInterval(2 * time.Second)
	// 上传逻辑
	upload := func(url string) (string, string, error) {
		if err := ctx.Err(); err != nil {
			return "", "", err
		}
		resp, err := client.R().
			SetContext(ctx).
			SetHeader("Authorization", token).
			SetFileBytes("file", filepath.Base(path), content).
			Post(url)
		if err != nil {
			return "", "", fmt.Errorf("failed to make request to %s: %w", url, err)
		}
		if resp.StatusCode >= 200 && resp.StatusCode <= 299 && resp.String() != "" {
			fileID := strings.TrimSpace(resp.String())
			if strings.Contains(fileID, "show") {
				fileID = fileID[strings.LastIndex(fileID, "/")+1:]
			}
			httpsURL := fmt.Sprintf("https://paste.spiritlhl.net/#/show/%s", fileID)
			return httpsURL, httpsURL, nil
		}
		return "", "", fmt.Errorf("upload failed for %s with status code: %d", url, resp.StatusCode)
	}
	// 尝试上传到主URL
	httpURL, httpsURL, err := upload(primaryURL)
	if err != nil {
		return "", "", fmt.Errorf("failed to upload to canonical HTTPS endpoint: %w", err)
	}
	return httpURL, httpsURL, nil
}

// WriteReportFile replaces a report only after all of its new bytes have
// been written and closed. A failed or canceled write preserves the previous report.
func WriteReportFile(ctx context.Context, path string, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// Never replace a directory or a device with a regular report file.
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0 {
		return fmt.Errorf("invalid report destination: %s", path)
	} else if err != nil && !os.IsNotExist(err) {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".goecs-report-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(data)
	closeErr := file.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return closeErr
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

// ProcessAndUpload 创建结果文件并上传文件
func ProcessAndUpload(output string, filePath string, enableUplaod bool, language string) (string, string) {
	// 使用 defer 来处理 panic
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(os.Stderr, "[ERROR] Fatal error during upload: %v\n", r)
		}
	}()
	ansiRegex := regexp.MustCompile("\x1B\\[[0-9;]+[a-zA-Z]")
	cleanedOutput := ansiRegex.ReplaceAllString(output, "")
	if strings.TrimSpace(cleanedOutput) == "" {
		return "", ""
	}
	if err := WriteReportFile(context.Background(), filePath, []byte(cleanedOutput)); err != nil {
		if language == "zh" {
			fmt.Println("无法写入文件:", err)
		} else {
			fmt.Println("Failed to write file:", err)
		}
		return "", ""
	}
	if language == "zh" {
		fmt.Printf("测试结果已写入 %s\n", filePath)
	} else {
		fmt.Printf("Test results written to %s\n", filePath)
	}
	if enableUplaod {
		http_url, https_url, err := UploadReportContext(context.Background(), filePath, []byte(cleanedOutput))
		if err != nil {
			if language == "zh" {
				fmt.Println("上传失败，无法生成链接")
			} else {
				fmt.Println("Upload failed, unable to generate link")
			}
			fmt.Println(err.Error())
			return "", ""
		}
		return http_url, https_url
	}
	return "", ""
}

var StackType string

type NetCheckResult struct {
	HasIPv4      bool
	HasIPv6      bool
	Connected    bool
	StackType    string // "IPv4", "IPv6", "DualStack", "None"
	DNSRequested string
	DNSActive    string
	DNSFallback  bool
	DNSProvider  string
	DNSReason    string
}

func (result NetCheckResult) IPv6Only() bool {
	return result.Connected && (strings.EqualFold(result.StackType, "ipv6") ||
		(result.StackType == "" && result.HasIPv6 && !result.HasIPv4))
}

// ConfigureDNS installs a process-local encrypted DNS fallback. Auto retains
// the system resolver unless the resolver itself confirms it is unavailable.
// An offline auto precheck gets a bounded fixed-address encrypted DNS query
// before attempting fallback; explicit DoH and DoT always run their own probe.
// It never rewrites host resolver files.
func ConfigureDNS(ctx context.Context, mode string, preCheck *NetCheckResult) dnsresolver.Status {
	requested := dnsresolver.ParseMode(mode)
	status := dnsresolver.Status{Requested: requested, Active: dnsresolver.ModeUnavailable, Reason: "network unavailable"}
	config := dnsresolver.Config{Mode: requested, RequireIPv6: preCheck != nil && preCheck.IPv6Only()}
	// Explicit encrypted modes remain useful when the generic connectivity
	// probe has a false negative because it uses a different protocol or route.
	if preCheck == nil || preCheck.Connected || requested == dnsresolver.ModeDoH || requested == dnsresolver.ModeDoT {
		status = dnsConfigureFn(ctx, config)
	} else if requested == dnsresolver.ModeAuto {
		if stack, reachable := dnsBootstrapReachableFn(ctx, config); reachable {
			config.RequireIPv6 = stack == "IPv6"
			status = dnsConfigureFn(ctx, config)
		} else {
			status.Reason = "encrypted DNS endpoint unreachable"
			dnsShutdownFn()
		}
	} else {
		dnsShutdownFn()
	}
	applyDNSStatus(preCheck, status)
	return status
}

// EnsureDNS configures DNS for API callers that did not already run the CLI
// startup sequence, while preserving a matching resolver installed by it.
func EnsureDNS(ctx context.Context, mode string, preCheck *NetCheckResult) dnsresolver.Status {
	requested := dnsresolver.ParseMode(mode)
	current := dnsCurrentStatusFn()
	if preCheck == nil || !preCheck.Connected || current.Requested != requested || current.Active == "" || current.Active == dnsresolver.ModeUnavailable {
		return ConfigureDNS(ctx, mode, preCheck)
	}
	applyDNSStatus(preCheck, current)
	return current
}

// ShutdownDNS releases the optional loopback resolver. It is safe to call on
// every process shutdown and restores the prior standard-library resolver.
func ShutdownDNS() {
	dnsShutdownFn()
}

func applyDNSStatus(preCheck *NetCheckResult, status dnsresolver.Status) {
	if preCheck == nil {
		return
	}
	preCheck.DNSRequested = string(status.Requested)
	preCheck.DNSActive = string(status.Active)
	preCheck.DNSFallback = status.Fallback
	preCheck.DNSProvider = status.Provider
	preCheck.DNSReason = status.Reason
	if !preCheck.Connected && (status.Active == dnsresolver.ModeDoH || status.Active == dnsresolver.ModeDoT) {
		preCheck.Connected = true
		switch status.Stack {
		case "IPv4":
			preCheck.HasIPv4 = true
		case "IPv6":
			preCheck.HasIPv6 = true
		}
		if status.Stack != "" {
			preCheck.StackType = status.Stack
			StackType = status.Stack
			butils.StackType = status.Stack
		}
	}
}

// DNSStatusText returns a concise, user-facing resolver state for CLI and TUI
// surfaces. Empty means DNS has not been configured for this run yet.
func DNSStatusText(preCheck NetCheckResult, language string) string {
	if preCheck.DNSActive == "" {
		return ""
	}
	provider := strings.TrimSpace(preCheck.DNSProvider)
	suffix := ""
	if provider != "" {
		suffix = " (" + provider + ")"
	}
	if language == "zh" {
		switch preCheck.DNSActive {
		case "system":
			if strings.TrimSpace(preCheck.DNSReason) != "" {
				return "[DNS] 系统解析探测结果不确定，保留系统解析器"
			}
			return "[DNS] 使用系统解析器"
		case "doh":
			if preCheck.DNSFallback {
				return "[DNS] 系统解析不可用，已启用内置 DoH 回退" + suffix
			}
			return "[DNS] 使用内置 DoH" + suffix
		case "dot":
			if preCheck.DNSFallback {
				return "[DNS] 系统解析不可用，已启用内置 DoT 回退" + suffix
			}
			return "[DNS] 使用内置 DoT" + suffix
		default:
			if reason := strings.TrimSpace(preCheck.DNSReason); reason != "" {
				return "[DNS] 解析不可用: " + reason
			}
			return "[DNS] 解析不可用"
		}
	}
	switch preCheck.DNSActive {
	case "system":
		if strings.TrimSpace(preCheck.DNSReason) != "" {
			return "[DNS] System resolver probe was inconclusive; preserving system resolver"
		}
		return "[DNS] Using the system resolver"
	case "doh":
		if preCheck.DNSFallback {
			return "[DNS] System DNS unavailable; built-in DoH fallback active" + suffix
		}
		return "[DNS] Using built-in DoH" + suffix
	case "dot":
		if preCheck.DNSFallback {
			return "[DNS] System DNS unavailable; built-in DoT fallback active" + suffix
		}
		return "[DNS] Using built-in DoT" + suffix
	default:
		if reason := strings.TrimSpace(preCheck.DNSReason); reason != "" {
			return "[DNS] Resolver unavailable: " + reason
		}
		return "[DNS] Resolver unavailable"
	}
}

func makeResolver(proto, dnsAddr string) *net.Resolver {
	return &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
			d := net.Dialer{
				Timeout: 5 * time.Second,
			}
			return d.DialContext(ctx, proto, dnsAddr)
		},
	}
}

// precheckFamilyDialContext keeps the destination TCP family aligned with a
// precheck's resolver family. http.Transport otherwise supplies generic tcp,
// which can follow a preferred AAAA answer on a dual-stack host.
func precheckFamilyDialContext(dial func(context.Context, string, string) (net.Conn, error), family string) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, _ string, address string) (net.Conn, error) {
		return dial(ctx, family, address)
	}
}

// 前置联网能力检测
func CheckPublicAccess(timeout time.Duration) NetCheckResult {
	if timeout < 2*time.Second {
		timeout = 2 * time.Second
	}
	var wg sync.WaitGroup
	resultChan := make(chan string, 8)
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	checks := []struct {
		Tag  string
		Addr string
		Kind string // udp4, udp6, http4, http6
	}{
		// UDP DNS
		{"IPv4", "223.5.5.5:53", "udp4"},              // 阿里 DNS
		{"IPv4", "8.8.8.8:53", "udp4"},                // Google DNS
		{"IPv6", "[2400:3200::1]:53", "udp6"},         // 阿里 IPv6 DNS
		{"IPv6", "[2001:4860:4860::8888]:53", "udp6"}, // Google IPv6 DNS
		// HTTP HEAD
		{"IPv4", "https://www.baidu.com", "http4"},          // 百度
		{"IPv4", "https://1.1.1.1", "http4"},                // Cloudflare
		{"IPv6", "https://[2400:3200::1]", "http6"},         // 阿里 IPv6
		{"IPv6", "https://[2606:4700:4700::1111]", "http6"}, // Cloudflare IPv6
	}
	for _, check := range checks {
		wg.Add(1)
		go func(tag, addr, kind string) {
			defer wg.Done()
			defer func() {
				if r := recover(); r != nil {
					// 记录panic但不影响其他检查，输出到stderr避免污染主输出
					fmt.Fprintf(os.Stderr, "[WARN] Panic in network check for %s (%s): %v\n", tag, addr, r)
				}
			}()
			switch kind {
			case "udp4", "udp6":
				probeCtx, cancel := context.WithTimeout(ctx, timeout/3)
				defer cancel()
				protocol := "ip4"
				if kind == "udp6" {
					protocol = "ip6"
				}
				// A UDP socket can connect even when its gateway has no public
				// route. Count this family only after receiving a DNS answer.
				ips, err := makeResolver(kind, addr).LookupIP(probeCtx, protocol, "example.com")
				if err == nil && len(ips) > 0 {
					select {
					case resultChan <- tag:
					case <-ctx.Done():
						return
					}
				}
			case "http4", "http6":
				probeTimeout := timeout / 2
				var resolver *net.Resolver
				family := "tcp4"
				if kind == "http4" {
					resolver = makeResolver("udp4", "223.5.5.5:53")
				} else {
					resolver = makeResolver("udp6", "[2400:3200::1]:53")
					family = "tcp6"
				}
				dialer := &net.Dialer{
					Timeout:  probeTimeout,
					Resolver: resolver,
				}
				dial := dialer.DialContext
				if addr == "https://1.1.1.1" || addr == "https://[2606:4700:4700::1111]" {
					endpoint := strings.TrimPrefix(addr, "https://") + ":443"
					dial = func(ctx context.Context, network, _ string) (net.Conn, error) {
						return dialer.DialContext(ctx, network, endpoint)
					}
					addr = "https://one.one.one.one/"
				}
				transport := &http.Transport{
					// http.Transport requests the generic tcp network. Preserve the
					// intended health-check family explicitly so an AAAA-first DNS
					// response cannot make the IPv4 probe succeed over IPv6.
					DialContext:           precheckFamilyDialContext(dial, family),
					MaxIdleConns:          1,
					MaxIdleConnsPerHost:   1,
					IdleConnTimeout:       time.Second,
					TLSHandshakeTimeout:   probeTimeout,
					ResponseHeaderTimeout: probeTimeout,
					DisableKeepAlives:     true,
				}
				client := &http.Client{
					Timeout:   probeTimeout,
					Transport: transport,
					CheckRedirect: func(req *http.Request, via []*http.Request) error {
						return http.ErrUseLastResponse
					},
				}
				req, err := http.NewRequestWithContext(ctx, "HEAD", addr, nil)
				if err != nil {
					return
				}
				resp, err := client.Do(req)
				if err == nil && resp != nil {
					if resp.Body != nil {
						resp.Body.Close()
					}
					if resp.StatusCode < 500 {
						select {
						case resultChan <- tag:
						case <-ctx.Done():
							return
						}
					}
				}
			}
		}(check.Tag, check.Addr, check.Kind)
	}
	go func() {
		wg.Wait()
		close(resultChan)
	}()
	hasV4 := false
	hasV6 := false
	for {
		select {
		case res, ok := <-resultChan:
			if !ok {
				goto result
			}
			if res == "IPv4" {
				hasV4 = true
			}
			if res == "IPv6" {
				hasV6 = true
			}
		case <-ctx.Done():
			goto result
		}
	}
result:
	stack := "None"
	if hasV4 && hasV6 {
		stack = "DualStack"
	} else if hasV4 {
		stack = "IPv4"
	} else if hasV6 {
		stack = "IPv6"
	}
	StackType = stack
	butils.StackType = stack
	return NetCheckResult{
		HasIPv4:   hasV4,
		HasIPv6:   hasV6,
		Connected: hasV4 || hasV6,
		StackType: stack,
	}
}

// 获取每日/总的程序执行统计信息
func GetGoescStats() (*StatsResponse, error) {
	client := req.C().SetTimeout(5 * time.Second)
	var stats StatsResponse
	resp, err := client.R().
		SetSuccessResult(&stats).
		Get("https://hits.spiritlhl.net/goecs")
	if err != nil {
		return nil, err
	}
	if !resp.IsSuccessState() {
		return nil, fmt.Errorf("unexpected status code: %d", resp.StatusCode)
	}
	return &stats, nil
}

// 统计结果单位转换
func FormatGoecsNumber(num int) string {
	if num >= 1000000 {
		return fmt.Sprintf("%.1fM", float64(num)/1000000)
	} else if num >= 1000 {
		return fmt.Sprintf("%.1fK", float64(num)/1000)
	}
	return fmt.Sprintf("%d", num)
}

// 通过Github的API检索仓库最新TAG的版本
func GetLatestEcsRelease() (*GitHubRelease, error) {
	urls := []string{
		"https://api.github.com/repos/oneclickvirt/ecs/releases/latest",
		"https://fd.spiritlhl.top/https://api.github.com/repos/oneclickvirt/ecs/releases/latest",
		"https://githubapi.spiritlhl.top/repos/oneclickvirt/ecs/releases/latest",
		"https://githubapi.spiritlhl.workers.dev/repos/oneclickvirt/ecs/releases/latest",
	}
	client := req.C().SetTimeout(3 * time.Second)
	for _, url := range urls {
		var release GitHubRelease
		resp, err := client.R().
			SetSuccessResult(&release).
			Get(url)
		if err != nil {
			continue
		}
		if resp.IsSuccessState() && release.TagName != "" {
			return &release, nil
		}
	}
	return nil, fmt.Errorf("failed to fetch release from all sources")
}

// 比较程序版本是否需要升级
func CompareVersions(v1, v2 string) int {
	normalize := func(s string) []int {
		s = strings.TrimPrefix(strings.ToLower(s), "v")
		parts := strings.Split(s, ".")
		result := make([]int, 3)
		for i := 0; i < 3 && i < len(parts); i++ {
			n, _ := strconv.Atoi(parts[i])
			result[i] = n
		}
		return result
	}
	a := normalize(v1)
	b := normalize(v2)
	for i := 0; i < 3; i++ {
		if a[i] < b[i] {
			return -1
		} else if a[i] > b[i] {
			return 1
		}
	}
	return 0
}
