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
