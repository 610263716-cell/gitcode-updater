package main

import (
	"context"
	"fmt"
	"log"

	"github.com/610263716-cell/gitcode-updater/updater"
)

var appVersion = "0.2.0"

func main() {
	// 1. 必须在任何 GUI 初始化之前拦截 --verify-self=<marker>
	updater.HandleVerifySelf(appVersion, func() error {
		// 可选：在这里校验内嵌前端或离线数据能否正常加载
		return nil
	})

	// 2. 清理上一次自更新留下的 *.exe.old 备份文件
	updater.CleanupOldExecutable()

	// 3. 初始化双源自动更新服务（GitCode 国内直链 + GitHub 海外直链，按系统区域自动选主源并互相回退）
	//    若只配置其中一个仓库，也会正常工作；若使用 MyGo，可将 RelaunchFn 设为 mygo.App.Relaunch
	svc := updater.New(updater.Config{
		CurrentVersion: appVersion,
		GitCodeRepo:    "YourOrg/your-app-releases",
		GitHubRepo:     "YourOrg/your-app-releases",
		SourceOrder:    updater.OrderAuto, // 中文系统优先 GitCode→GitHub；海外系统优先 GitHub→GitCode
		Language:       "auto",            // 随系统语言自动切换中/英文提示
		UserAgent:      "your-app-updater",
		AssetKeyword:   "windows",
		MinExeBytes:    2 << 20,
		RelaunchFn:     nil,
	})

	// 启动期静默检查：断网/无更新源时返回 state="offline"，不打扰离线用户
	st := svc.CheckForUpdateSilent(context.Background())
	log.Printf("update state=%s source=%s latest=%s msg=%s", st.State, st.Source, st.LatestVersion, st.Message)
	fmt.Println("Bind svc (GetStatus / CheckForUpdate / CheckForUpdateSilent / InstallAndRelaunch / OpenReleasePage) to your desktop UI.")
}
