# language: zh-CN
#
# ssh 进箱子。
#
# 机器上有个内嵌的 ssh 服务端：连进来的是一个会话，会话落进箱子里 ——
# 箱子里面不用装 sshd，rootfs 也不用改。命令是 podman exec 跑起来的，
# 跑在箱子自己的环境里。
#
# 谁进哪个箱子不是 ssh 的用户名说了算，是隧道说了算：publish 绑的是箱子，
# 名字只是给人看的。
功能: ssh
  作为 tnt 的使用者
  我要能 ssh 进我的箱子
  以便在远端的环境里工作

  场景: 进去跑一条命令
    假如 我有一个 project
    并且 我有权限使用机群 pool
    并且 我把机器接入机群 pool
    并且 我启动真网关
    并且 网关已经报出自己的地址
    并且 我启动 "tnt fleet node --sandbox stub"
    并且 节点已经连上平台
    当 我清空输出
    并且 我执行 "tnt box create mybox"
    那么 退出码应该是 0
    当 我执行 "tnt box ssh mybox -- echo hello"
    那么 退出码应该是 0
    并且 输出应该包含 hello

  场景: 命令的退出码就是它的退出码
    假如 我有一个 project
    并且 我有权限使用机群 pool
    并且 我把机器接入机群 pool
    并且 我启动真网关
    并且 网关已经报出自己的地址
    并且 我启动 "tnt fleet node --sandbox stub"
    并且 节点已经连上平台
    当 我清空输出
    并且 我执行 "tnt box create mybox"
    那么 退出码应该是 0
    当 我执行 "tnt box ssh mybox -- exit 42"
    那么 退出码应该是 42

  场景: --stdio 是字节管道
    假如 我有一个 project
    并且 我的标准输入是 "hello"
    并且 平台 API 由假服务应答
    当 我执行 "tnt box ssh mybox --stdio"
    那么 退出码应该是 0
    并且 输出应该包含 hello

  场景: 进不去别人的箱子
    假如 我有一个 project
    并且 我有另一个 project
    当 我用另一个 project 执行 "tnt box ssh mybox -- echo hello"
    那么 退出码应该是 1
    并且 错误输出应该包含 no box matches

  场景: 箱子不存在就说清楚
    假如 我有一个 project
    当 我执行 "tnt box ssh nosuchbox -- echo hello"
    那么 退出码应该是 1
    并且 错误输出应该包含 no box matches

  场景: 打印 ssh 配置
    当 我执行 "tnt box ssh --print-config"
    那么 退出码应该是 0
    并且 输出应该包含 ProxyCommand
    并且 输出应该包含 box ssh --stdio

  场景: 端口转发进箱子里
    假如 我有一个 project
    并且 我有权限使用机群 pool
    并且 我把机器接入机群 pool
    并且 我启动真网关
    并且 网关已经报出自己的地址
    并且 我启动 "tnt fleet node --sandbox stub"
    并且 节点已经连上平台
    当 我清空输出
    并且 我执行 "tnt box create mybox"
    那么 退出码应该是 0
    当 我启动 "tnt box ssh mybox --forward 18096:80"
    并且 我连接到 127.0.0.1:18096 并发送 "GET / HTTP/1.0\n\n"
    那么 我应该收到包含 TNT local box
    当 我停止它

  场景: 命令以箱子里那个用户跑
    假如 我有一个 project
    并且 我有权限使用机群 pool
    并且 我把机器接入机群 pool
    并且 我启动真网关
    并且 网关已经报出自己的地址
    并且 我启动 "tnt fleet node --sandbox stub"
    并且 节点已经连上平台
    当 我清空输出
    并且 我执行 "tnt box create mybox"
    那么 退出码应该是 0
    当 我执行 "tnt box ssh mybox --user alice -- id"
    那么 退出码应该是 0
    并且 输出应该包含 as alice

  场景: sftp 走的是箱子里的 sftp 服务
    假如 我有一个 project
    并且 我有权限使用机群 pool
    并且 我把机器接入机群 pool
    并且 我启动真网关
    并且 网关已经报出自己的地址
    并且 我启动 "tnt fleet node --sandbox stub"
    并且 节点已经连上平台
    当 我清空输出
    并且 我执行 "tnt box create mybox"
    那么 退出码应该是 0
    当 我执行 "tnt box ssh mybox --sftp"
    那么 退出码应该是 0
    并且 输出应该包含 sftp-server

  场景: agent 转发把客户端的 agent 送进箱子
    假如 我有一个 project
    并且 我有权限使用机群 pool
    并且 我把机器接入机群 pool
    并且 我启动真网关
    并且 网关已经报出自己的地址
    并且 我启动 "tnt fleet node --sandbox stub"
    并且 节点已经连上平台
    并且 我的 ssh agent 准备好了
    当 我清空输出
    并且 我执行 "tnt box create mybox"
    那么 退出码应该是 0
    当 我执行 "tnt box ssh mybox --agent -- id"
    那么 退出码应该是 0
    并且 输出应该包含 SSH_AUTH_SOCK

  场景: 反向转发让箱子里的程序能到我本机
    假如 我有一个 project
    并且 我有权限使用机群 pool
    并且 我把机器接入机群 pool
    并且 我启动真网关
    并且 网关已经报出自己的地址
    并且 我启动 "tnt fleet node --sandbox stub"
    并且 节点已经连上平台
    当 我清空输出
    并且 我执行 "tnt box create mybox"
    那么 退出码应该是 0
    当 我在 18099 上开一个本地服务
    并且 我启动 "tnt box ssh mybox --remote-forward 18098:127.0.0.1:18099"
    并且 错误输出最终应该包含 "the remote forward is ready"
    并且 我连接到 127.0.0.1:18098 并发送 "hello"
    那么 我应该收到包含 hello
    当 我停止它

  场景: 反向转发的写法不对就说清楚
    假如 我有一个 project
    当 我执行 "tnt box ssh mybox --remote-forward nonsense"
    那么 退出码应该是 2
    并且 错误输出应该包含 remote_port:local_address:local_port

  场景: --tty 给命令一个终端
    假如 我有一个 project
    并且 我有权限使用机群 pool
    并且 我把机器接入机群 pool
    并且 我启动真网关
    并且 网关已经报出自己的地址
    并且 我启动 "tnt fleet node --sandbox stub"
    并且 节点已经连上平台
    当 我清空输出
    并且 我执行 "tnt box create mybox"
    那么 退出码应该是 0
    当 我执行 "tnt box ssh mybox --tty -- id"
    那么 退出码应该是 0
    并且 输出应该包含 has a terminal

  场景: --env 给箱子里的命令带上变量
    假如 我有一个 project
    并且 我有权限使用机群 pool
    并且 我把机器接入机群 pool
    并且 我启动真网关
    并且 网关已经报出自己的地址
    并且 我启动 "tnt fleet node --sandbox stub"
    并且 节点已经连上平台
    当 我清空输出
    并且 我执行 "tnt box create mybox"
    那么 退出码应该是 0
    当 我执行 "tnt box ssh mybox --env FOO=bar -- id"
    那么 退出码应该是 0
    并且 输出应该包含 FOO=bar

  场景: --stdio 的时候别的标志没有意义
    假如 我有一个 project
    当 我执行 "tnt box ssh mybox --stdio --forward 18098:80"
    那么 退出码应该是 2
    并且 错误输出应该包含 means nothing with --stdio

  场景: --stdio 的时候反向转发也没有意义
    假如 我有一个 project
    当 我执行 "tnt box ssh mybox --stdio --remote-forward 18098:127.0.0.1:18099"
    那么 退出码应该是 2
    并且 错误输出应该包含 means nothing with --stdio

  场景: sftp 和命令不能一起来
    假如 我有一个 project
    当 我执行 "tnt box ssh mybox --sftp -- ls"
    那么 退出码应该是 2
    并且 错误输出应该包含 either the sftp subsystem or a command
