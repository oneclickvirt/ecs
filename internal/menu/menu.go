package menu

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"sync"
	"syscall"

	"github.com/oneclickvirt/ecs/internal/params"
	"github.com/oneclickvirt/ecs/utils"
)

// GetMenuChoice prompts user for menu choice
func GetMenuChoice(language string) string {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, os.Interrupt, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sigChan)

	go func() {
		select {
		case <-sigChan:
			if language == "zh" {
				fmt.Println("\n程序在选择过程中被用户中断")
			} else {
				fmt.Println("\nProgram interrupted by user during selection")
			}
			os.Exit(0)
		case <-ctx.Done():
			return
		}
	}()

	for {
		var input string
		if language == "zh" {
			fmt.Print("请输入选项: ")
		} else {
			fmt.Print("Please enter your choice: ")
		}
		if _, err := fmt.Scanln(&input); err == io.EOF {
			return "0"
		}
		input = strings.TrimSpace(input)
		input = strings.TrimRight(input, "\n")

		re := regexp.MustCompile(`^\d+$`)
		if re.MatchString(input) {
			inChoice := input
			switch inChoice {
			case "0", "1", "2", "3", "4", "5", "6", "7", "8", "9", "10", "11", "12":
				return inChoice
			default:
				if language == "zh" {
					fmt.Println("无效的选项")
				} else {
					fmt.Println("Invalid choice")
				}
			}
		} else {
			if language == "zh" {
				fmt.Println("输入错误，请输入一个纯数字")
			} else {
				fmt.Println("Invalid input, please enter a number")
			}
		}
	}
}

// PrintMenuOptions displays menu options
func PrintMenuOptions(preCheck utils.NetCheckResult, config *params.Config) {
	var stats *utils.StatsResponse
	var statsErr error
	var githubInfo *utils.GitHubRelease
	var githubErr error
	if preCheck.Connected {
		var pwg sync.WaitGroup
		pwg.Add(2)
		go func() {
			defer pwg.Done()
			stats, statsErr = utils.GetGoescStats()
		}()
		go func() {
			defer pwg.Done()
			githubInfo, githubErr = utils.GetLatestEcsRelease()
		}()
		pwg.Wait()
	} else {
		statsErr = fmt.Errorf("network not connected")
		githubErr = fmt.Errorf("network not connected")
	}
	var statsInfo string
	var cmp int
	if preCheck.Connected {
		if statsErr != nil {
			statsInfo = "NULL"
		} else {
			switch config.Language {
			case "zh":
				statsInfo = fmt.Sprintf("总使用量: %s | 今日使用: %s",
					utils.FormatGoecsNumber(stats.Total),
					utils.FormatGoecsNumber(stats.Daily))
			case "en":
				statsInfo = fmt.Sprintf("Total Usage: %s | Daily Usage: %s",
					utils.FormatGoecsNumber(stats.Total),
					utils.FormatGoecsNumber(stats.Daily))
			}
		}
		if githubErr == nil {
			cmp = utils.CompareVersions(config.EcsVersion, githubInfo.TagName)
		} else {
			cmp = 0
		}
	}
	switch config.Language {
	case "zh":
		fmt.Printf("VPS融合怪版本: %s\n", config.EcsVersion)
		if preCheck.Connected {
			switch cmp {
			case -1:
				fmt.Printf("检测到新版本 %s 如有必要请更新！\n", githubInfo.TagName)
			}
			fmt.Printf("使用统计: %s\n", statsInfo)
		}
		fmt.Println("1. 融合怪完全体(能测全测，性能检测顺序检测，其余项目并发，适合精确测试需求)")
		fmt.Println("2. 融合怪并发完全体(能测全测，但仅限性能强劲时使用，最短耗时但性能测试不精确)")
		fmt.Println("3. 极简版(系统信息+CPU+内存+磁盘+测速节点4个)")
		fmt.Println("4. 精简版(系统信息+CPU+内存+磁盘+跨国平台解锁+路由+TCP握手+测速节点4个)")
		fmt.Println("5. 精简网络版(系统信息+CPU+内存+磁盘+回程+路由+TCP握手+测速节点4个)")
		fmt.Println("6. 精简解锁版(系统信息+CPU+内存+磁盘IO+跨国平台解锁+测速节点4个)")
		fmt.Println("7. 网络单项(IP质量检测+上游及三网回程+广州三网回程详细路由+全国延迟+TCP握手+TGDC+网站延迟+测速节点4个)")
		fmt.Println("8. 解锁单项(跨国平台解锁)")
		fmt.Println("9. 硬件单项(系统信息+CPU+dd磁盘测试+fio磁盘测试)")
		fmt.Println("10. IP质量检测(15个数据库的IP质量检测+邮件端口检测)")
		fmt.Println("11. 三网回程线路检测+三网回程详细路由(北京上海广州成都)+全国延迟+TCP握手+TGDC+网站延迟")
		fmt.Println("0. 退出程序")
		fmt.Println("12. 自动升级本体(从官方 GitHub Release 安全更新 GoECS，本次不执行测试)")
	case "en":
		fmt.Printf("VPS Fusion Monster Test Version: %s\n", config.EcsVersion)
		if preCheck.Connected {
			switch cmp {
			case -1:
				fmt.Printf("New version detected %s update if necessary!\n", githubInfo.TagName)
			}
			fmt.Printf("%s\n", statsInfo)
		}
		fmt.Println("1. Full Suite (Sequential Performance Tests, Concurrent Remaining Tests)")
		fmt.Println("2. Full Concurrent Suite (Fastest, Performance Measurements Are Not Precise)")
		fmt.Println("3. Minimal Test Suite (System Info + CPU + Memory + Disk + 5 Speed Test Nodes)")
		fmt.Println("4. Standard Test Suite (System Info + CPU + Memory + Disk + International Platform Unlock + Routing + TCP Handshake + 5 Speed Test Nodes)")
		fmt.Println("5. Network-Focused Test Suite (System Info + CPU + Memory + Disk + Backtrace + Routing + TCP Handshake + 5 Speed Test Nodes)")
		fmt.Println("6. Unlock-Focused Test Suite (System Info + CPU + Memory + Disk IO + International Platform Unlock + 5 Speed Test Nodes)")
		fmt.Println("7. Network-Only Test (IP Quality Test + Upstream & 3-Network Backtrace + Guangzhou 3-Network Detailed Routing + National Latency + TCP Handshake + TGDC + Websites + 11 Speed Test Nodes)")
		fmt.Println("8. Unlock-Only Test (International Platform Unlock)")
		fmt.Println("9. Hardware-Only Test (System Info + CPU + Memory + dd Disk Test + fio Disk Test)")
		fmt.Println("10. IP Quality Test (IP Test with 15 Databases + Email Port Test)")
		fmt.Println("11. 3-Network Backtrace + Detailed Routes (Beijing/Shanghai/Guangzhou/Chengdu) + National Latency + TCP Handshake + TGDC + Websites")
		fmt.Println("0. Exit Program")
		fmt.Println("12. Update GoECS (safely update from the official GitHub Release; no tests run)")
	}
}

func resetMenuSelectedStatuses(config *params.Config) {
	config.BasicStatus = false
	config.CpuTestStatus = false
	config.MemoryTestStatus = false
	config.DiskTestStatus = false
	config.UtTestStatus = false
	config.SecurityTestStatus = false
	config.EmailTestStatus = false
	config.BacktraceStatus = false
	config.Nt3Status = false
	config.SpeedTestStatus = false
	config.PingTestStatus = false
	config.TgdcTestStatus = false
	config.WebTestStatus = false
	config.TCPProbeStatus = false
	config.OnlyIpInfoCheck = false
	config.OnlyChinaTest = false
	config.AutoChangeDiskMethod = true
}

func applyMenuResult(preCheck utils.NetCheckResult, config *params.Config, result tuiResult, savedParams map[string]interface{}) {
	config.Language = result.language
	resetMenuSelectedStatuses(config)

	if result.custom {
		config.RestoreUserSetParams(savedParams)
		config.Choice = "custom"
		applyCustomResult(result, preCheck, config)
		if config.SpeedTestStatus {
			config.OnlyChinaTest = utils.CheckChinaWithNetwork(config.EnableLogger, config.Language, speedNetworkForMenu(preCheck.StackType))
		}
		config.ValidateParams()
		return
	}

	config.Choice = result.choice
	switch result.choice {
	case "0":
		os.Exit(0)
	case "1":
		SetFullTestStatus(preCheck, config)
	case "2":
		SetFullConcurrentTestStatus(preCheck, config)
	case "3":
		SetMinimalTestStatus(preCheck, config)
	case "4":
		SetStandardTestStatus(preCheck, config)
	case "5":
		SetNetworkFocusedTestStatus(preCheck, config)
	case "6":
		SetUnlockFocusedTestStatus(preCheck, config)
	case "7":
		SetNetworkOnlyTestStatus(config)
	case "8":
		SetUnlockOnlyTestStatus(config)
	case "9":
		SetHardwareOnlyTestStatus(preCheck, config)
	case "10":
		SetIPQualityTestStatus(config)
	case "11":
		config.Nt3Location = "ALL"
		SetRouteTestStatus(config)
	case "12":
		// The main package handles the update after the menu returns. Keep the
		// choice in the config so both the Bubble Tea and classic menu paths
		// share the same dispatch point and never start benchmark stages.
		return
	}
	config.RestoreUserSetParams(savedParams)
	config.AnalyzeResult = result.mainAnalyze
	config.EnableUpload = result.mainUpload
	if (result.choice == "1" || result.choice == "2") && config.SpeedTestStatus {
		config.OnlyChinaTest = utils.CheckChinaWithNetwork(config.EnableLogger, config.Language, speedNetworkForMenu(preCheck.StackType))
	}
	config.ValidateParams()
}

func speedNetworkForMenu(stack string) string {
	switch strings.ToLower(strings.TrimSpace(stack)) {
	case "dualstack", "ipv4":
		return "tcp4"
	case "ipv6":
		return "tcp6"
	default:
		return ""
	}
}

// HandleMenuMode handles menu selection using the interactive TUI
func HandleMenuMode(preCheck utils.NetCheckResult, config *params.Config) {
	savedParams := config.SaveUserSetParams()
	result := RunTuiMenu(preCheck, config)
	if result.quit {
		os.Exit(0)
	}

	applyMenuResult(preCheck, config, result, savedParams)
}

// SetFullTestStatus enables all tests
func SetFullTestStatus(preCheck utils.NetCheckResult, config *params.Config) {
	config.ApplyFullTestPreset(preCheck.Connected)
}

// SetFullConcurrentTestStatus enables the complete coverage without option
// one's measurement-protection barriers.
func SetFullConcurrentTestStatus(preCheck utils.NetCheckResult, config *params.Config) {
	config.ApplyFullConcurrentTestPreset(preCheck.Connected)
}

// SetMinimalTestStatus sets minimal test configuration
func SetMinimalTestStatus(preCheck utils.NetCheckResult, config *params.Config) {
	config.BasicStatus = true
	config.CpuTestStatus = true
	config.MemoryTestStatus = true
	config.DiskTestStatus = true
	if preCheck.Connected {
		config.SpeedTestStatus = true
	}
}

// SetStandardTestStatus sets standard test configuration
func SetStandardTestStatus(preCheck utils.NetCheckResult, config *params.Config) {
	config.BasicStatus = true
	config.CpuTestStatus = true
	config.MemoryTestStatus = true
	config.DiskTestStatus = true
	if preCheck.Connected {
		config.UtTestStatus = true
		config.Nt3Status = true
		config.SpeedTestStatus = true
		config.TCPProbeStatus = true
	}
}

// SetNetworkFocusedTestStatus sets network-focused test configuration
func SetNetworkFocusedTestStatus(preCheck utils.NetCheckResult, config *params.Config) {
	config.BasicStatus = true
	config.CpuTestStatus = true
	config.MemoryTestStatus = true
	config.DiskTestStatus = true
	if preCheck.Connected {
		config.BacktraceStatus = true
		config.Nt3Status = true
		config.SpeedTestStatus = true
		config.TCPProbeStatus = true
	}
}

// SetUnlockFocusedTestStatus sets unlock-focused test configuration
func SetUnlockFocusedTestStatus(preCheck utils.NetCheckResult, config *params.Config) {
	config.BasicStatus = true
	config.CpuTestStatus = true
	config.MemoryTestStatus = true
	config.DiskTestStatus = true
	if preCheck.Connected {
		config.UtTestStatus = true
		config.SpeedTestStatus = true
	}
}

// SetNetworkOnlyTestStatus sets network-only test configuration
func SetNetworkOnlyTestStatus(config *params.Config) {
	config.OnlyIpInfoCheck = true
	config.SecurityTestStatus = true
	config.SpeedTestStatus = true
	config.BacktraceStatus = true
	config.Nt3Status = true
	config.PingTestStatus = true
	config.TgdcTestStatus = true
	config.WebTestStatus = true
	config.TCPProbeStatus = true
}

// SetUnlockOnlyTestStatus sets unlock-only test configuration
func SetUnlockOnlyTestStatus(config *params.Config) {
	config.OnlyIpInfoCheck = true
	config.UtTestStatus = true
}

// SetHardwareOnlyTestStatus sets hardware-only test configuration
func SetHardwareOnlyTestStatus(preCheck utils.NetCheckResult, config *params.Config) {
	_ = preCheck
	config.BasicStatus = true
	config.CpuTestStatus = true
	config.MemoryTestStatus = true
	config.DiskTestStatus = true
	config.SecurityTestStatus = false
	config.AutoChangeDiskMethod = false
}

// SetIPQualityTestStatus sets IP quality test configuration
func SetIPQualityTestStatus(config *params.Config) {
	config.OnlyIpInfoCheck = true
	config.SecurityTestStatus = true
	config.EmailTestStatus = true
}

// SetRouteTestStatus sets route test configuration
func SetRouteTestStatus(config *params.Config) {
	config.OnlyIpInfoCheck = true
	config.BacktraceStatus = true
	config.Nt3Status = true
	config.PingTestStatus = true
	config.TgdcTestStatus = true
	config.WebTestStatus = true
	config.TCPProbeStatus = true
}

// PrintInvalidChoice prints invalid choice message
func PrintInvalidChoice(language string) {
	if language == "zh" {
		fmt.Println("无效的选项")
	} else {
		fmt.Println("Invalid choice")
	}
}
