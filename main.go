// tnt — Trigger & Trial 命令行。
//
// 平台 API 还没上线（https://tnthub.com/api/v1/ 全是 404），所以命令默认
// 跑在本地数据上：`tnt auth login` 建 token，`tnt box create` 记沙箱，
// `tnt box port-forward` / `ssh-proxy` 通过进程内的网关连过去。
//
// `tnt server` 在本地把平台 API 这套 HTTP 接口起起来，这样 --endpoint
// 有东西可指，客户端的 HTTP 路径也能被真正跑到。
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"tnthub.com/tnt/internal/cli"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	env := cli.DefaultEnv()
	env.Stdin = os.Stdin
	env.Stdout = os.Stdout
	env.Stderr = os.Stderr

	os.Exit(cli.Run(ctx, os.Args[1:], env))
}
