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

  # 主机密钥是不记的：它是机器的，一台机器上一把，箱子换了机器就是另一
  # 把，记下来没有意义。既然不记，就不该每次连接都念一遍「Permanently
  # added … to the list of known hosts」—— ssh 在 INFO 上说这句话，所以
  # 配置里把它压到 ERROR。coder 的 ssh 配置也是这么做的。
  场景: 打印 ssh 配置
    当 我执行 "tnt box ssh --print-config"
    那么 退出码应该是 0
    并且 输出应该包含 ProxyCommand
    并且 输出应该包含 box ssh --stdio
    并且 输出应该包含 LogLevel ERROR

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

  # 箱子里跑的服务大多只听它自己的 127.0.0.1 —— npm run dev、vite、各种小
  # 服务都是这样。转发要能到那里去。
  #
  # 转发要去的地方，是在箱子里连的：客户端写的地址，是在箱子里解析、在箱
  # 子里连的。客户端写的 127.0.0.1 是箱子的 127.0.0.1。机器从外面连箱子的
  # 地址，只能到听在那个地址上的服务 —— 箱子的 loopback 上的服务，机器是
  # 够不着的（箱子有自己的网络，它的 loopback 是它自己的，外面的机器看不
  # 见）。
  #
  # 这一条对两种转发是一样的：tnt 客户端的 --forward，和普通 ssh 的 -L。
  场景: 转发能到箱子里只听 localhost 的服务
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
    当 我在箱子的 8080 端口开一个只听 127.0.0.1 的服务
    并且 我启动 "tnt box ssh mybox --forward 18095:8080"
    并且 我连接到 127.0.0.1:18095 并发送 "hello"
    那么 我应该收到包含 hello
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

  # sftp 服务是箱子自己的程序。发行版不把它放在 PATH 上：Ubuntu 在
  # /usr/lib/openssh，Fedora 在 /usr/libexec/openssh —— 箱子自己的 sshd
  # 也是照配置里的绝对路径跑它的，从来没要求过它在 PATH 上。所以找它的
  # 时候，PATH 之外也要看发行版放程序的地方。
  #
  # 箱子里没有它的时候，客户端要听到原因：scp 只说一句 Connection closed，
  # 人会以为是网络断了。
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

  场景: 箱子里没有 sftp server 时，客户端听到原因
    假如 我有一个 project
    并且 我有权限使用机群 pool
    并且 我把机器接入机群 pool
    并且 我启动真网关
    并且 网关已经报出自己的地址
    并且 我启动 "tnt fleet node --sandbox stub"
    并且 节点已经连上平台
    并且 箱子里没有 sftp server
    当 我清空输出
    并且 我执行 "tnt box create mybox"
    那么 退出码应该是 0
    当 我执行 "tnt box ssh mybox --sftp"
    那么 退出码应该是 1
    并且 错误输出应该包含 this box has no sftp server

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

  # 一个交互会话里，本地终端只做一件事：把键送进箱子。回显是箱子那边的
  # 终端做的 —— 本地终端要是自己再回显一遍，字就会在屏幕上出现两次。
  场景: 本地终端不回显敲进去的字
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
    当 我在一个终端里启动 "tnt box ssh mybox"
    并且 我在终端里输入 "echo MARKER"
    那么 终端里应该看不到 MARKER
    当 我停止它

  # 本地终端在会话期间被改成 raw（不翻译、不缓冲、不回显），会话结束时要
  # 还回去 —— 不然用户回到自己的 shell 里，终端就再也回不了车。
  场景: 会话结束后本地终端恢复原样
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
    当 我在一个终端里执行 "tnt box ssh mybox --tty -- echo hello"
    那么 退出码应该是 0
    并且 本地终端应该恢复原来的样子

  # 箱子里跑的程序要知道自己有多宽：它按这个宽度排版。客户端知道自己是
  # 多宽，机器负责把这个数带进去 —— 不是让程序自己去猜。
  场景: 箱子拿到的终端大小是客户端的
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
    当 我在一个 30 列 100 行的终端里执行 "tnt box ssh mybox --tty -- stty size"
    那么 退出码应该是 0
    并且 输出应该包含 30 100

  # 窗口被拉大了：箱子里那个程序要知道。
  场景: 窗口变了箱子里的终端大小跟着变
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
    当 我在一个 30 列 100 行的终端里启动 "tnt box ssh mybox"
    并且 我把终端变成 40 列 120 行
    那么 输出最终应该包含 40 120
    当 我停止它

  # 一个箱子可以同时有几个人在用。开两个窗口进同一个箱子，第二个窗口
  # 不能被第一个窗口挡住 —— 第一个窗口什么时候结束，跟第二个人没有
  # 关系。
  #
  # 机器给箱子开的那把锁是给箱子自己的状态用的：箱子在不在跑、它的地址
  # 是多少。会话不进那把锁：会话要多久，是会话自己的事。
  场景: 两个窗口可以同时进同一个箱子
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
    当 我在一个终端里启动 "tnt box ssh mybox"
    并且 我执行 "tnt box ssh mybox -- echo hello"
    那么 退出码应该是 0
    并且 输出应该包含 hello
    当 我停止它

  # 同时跑的命令，各说各的退出码。
  #
  # 命令在箱子里结束时，把自己的退出码留在箱子里 —— 留在自己的那一份
  # 上。箱子是大家的，落在同一个地方的那一份会被别人的命令踩掉。
  场景: 同时跑的命令各说各的退出码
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
    当 我在一个终端里启动 "tnt box ssh mybox"
    并且 我执行 "tnt box ssh mybox -- exit 42"
    那么 退出码应该是 42
    当 我停止它
