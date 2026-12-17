package main

import (
	"context"
	"fmt"
	"log"

	"github.com/610263716-cell/gitcode-updater/updater"
)

var appVersion = "0.1.0"

func main() {
	// 1. 必须在任何 GUI 初始化之前拦截 --verify-self=<marker>
	updater.HandleVerifySelf(appVersion, func() error {
		// 可选：在这里校验内嵌前端或离线数据能否正常加载
		return nil
	})

	// 2. 清理上一次自更新留下的 *.exe.old 备份文件
	updater.CleanupOldExecutable()

	// 3. 初始化通用 GitCode 自动更新服务
	//    若使用 MyGo：将 RelaunchFn 设为 mygo.App.Relaunch
	//    若留空：替换完成后会自动拉起新进程并退出旧进程
	svc := updater.New(updater.Config{
		CurrentVersion: appVersion,
		GitCodeRepo:    "YourOrg/your-app-releases",
		UserAgent:      "your-app-updater",
		AssetKeyword:   "windows",
		MinExeBytes:    2 << 20,
		RelaunchFn:     nil,
	})

	st := svc.CheckForUpdate(context.Background())
	log.Printf("update state=%s latest=%s msg=%s", st.State, st.LatestVersion, st.Message)
	fmt.Println("Bind svc (GetStatus / CheckForUpdate / InstallAndRelaunch / OpenReleasePage) to your desktop UI.")
}
