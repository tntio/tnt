# language: zh-CN
#
# 真网关：平台签证书、机器把端口发布上来、网关按名字把流量转进隧道。
#
# 别的 feature 里网关是假的 —— 假的 API 配假的网关，为的是看清 SNI 和
# 请求帧。这里是真的：真网关进程、真节点进程、平台签的证书、真的 TLS
# 握手，字节真的从客户端穿过网关和机器，落到机器那一侧的沙箱上。
功能: 网关
  作为 tnt 的使用者
  我要通过网关连进沙箱
  以便网关知道是谁在敲门、该把流量送到哪台机器

  场景: 网关跑起来并报出自己的地址
    当 我启动真网关
    那么 网关已经报出自己的地址
    并且 输出应该包含 tnt gateway listening on
    当 我停止网关

  场景: 端口转发穿过真网关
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
    当 我启动 "tnt box port-forward mybox 18090:80"
    并且 我连接到 127.0.0.1:18090 并发送 "GET / HTTP/1.0\n\n"
    那么 我应该收到包含 TNT local box
    当 我停止它
    当 我停止网关

  场景: 网关只认平台签的证书
    假如 我有一个 project
    并且 我已经创建了沙箱 mybox
    当 我启动真网关
    并且 网关已经报出自己的地址
    那么 没有证书的连接应该被网关拒绝
    当 我停止网关

  # 发布出去的端口，要去的地方也是在箱子里连的 —— 跟 ssh -L 一样。
  #
  # 箱子里跑的服务大多只听它自己的 127.0.0.1，机器从外面是够不着的（箱子
  # 有自己的网络，它的 loopback 是它自己的）。所以要去的地方，是箱子自己
  # 去连的。
  场景: 端口转发能到箱子里只听 localhost 的服务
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
    并且 我启动 "tnt box port-forward mybox 18092:8080"
    并且 我连接到 127.0.0.1:18092 并发送 "hello"
    那么 我应该收到包含 hello
    当 我停止它
    当 我停止网关

  # 机器是平台的机器，箱子是别人的箱子 —— 机器替箱子的主人把端口发布上来。
  # 机器用自己的身份发布，主人的 publish 不归它所有：网关认的是「这台机器
  # 带着这个箱子」，不是「这个 publish 是谁要的」。
  场景: 机器替别的 project 的箱子发布端口
    假如 我有一个 project
    并且 我有权限使用机群 pool
    并且 我把机器接入机群 pool
    并且 我启动真网关
    并且 网关已经报出自己的地址
    并且 我启动 "tnt fleet node --sandbox stub"
    并且 节点已经连上平台
    并且 平台把机群 pool 设置成公开
    并且 我有另一个 project
    当 我用另一个 project 执行 "tnt box create mybox"
    那么 退出码应该是 0
    当 我用另一个 project 启动 "tnt box port-forward mybox 18091:80"
    并且 我连接到 127.0.0.1:18091 并发送 "GET / HTTP/1.0\n\n"
    那么 我应该收到包含 TNT local box
    当 我停止它
    当 我停止网关

  # 公开端口：TLS 在网关终止，客户端不需要客户端证书；盒子里收到的是
  # 明文。名字不是凭证，是地址 —— publish 的意思就是“我确认它可以公开
  # 访问”。
  #
  # v1 只做 TLS 终止后的字节转发，不解析应用层协议：HTTP/1.1、WebSocket
  # 和任意明文 TCP 协议可用。
  #
  # 私有的 publish 仍然要客户端证书，见「网关只认平台签的证书」。
  场景: 公网名字不需要客户端证书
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
    并且 我在箱子的 8080 端口开一个只听 127.0.0.1 的服务
    并且 我执行 "tnt box publish mybox 8080 --name demo"
    那么 退出码应该是 0
    并且 输出应该包含 https://demo.tnthub.app
    当 我用名字 demo.tnthub.app 连接网关并发送 "hello"
    那么 我应该收到包含 hello

  # 发布不启动盒子：名字先落下来，盒子还在睡。第一次真的有人连进来，
  # 网关才把盒子叫起来；叫不起来就等到超时。
  场景: 第一次公网连接把睡着的盒子唤醒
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
    并且 我在箱子的 8080 端口开一个只听 127.0.0.1 的服务
    并且 我执行 "tnt box stop mybox"
    那么 沙箱 mybox 的状态应该是 suspend
    并且 我执行 "tnt box publish mybox 8080 --name demo"
    那么 退出码应该是 0
    并且 沙箱 mybox 的状态应该是 suspend
    当 我用名字 demo.tnthub.app 连接网关并发送 "hello"
    那么 我应该收到包含 hello
    并且 沙箱 mybox 的状态应该是 running

  # 端口写错不报错，连接会一直等到公网超时，然后才关掉。
  场景: 端口没在听，连接等到超时才失败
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
    并且 箱子的 9999 端口没有在听
    并且 我执行 "tnt box publish mybox 9999 --name dead"
    那么 退出码应该是 0
    当 我用名字 dead.tnthub.app 连接网关并发送 "hello"
    那么 网关应该等到超时才关掉这个连接

  场景: 取消发布后名字就不通了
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
    并且 我执行 "tnt box publish mybox 8080 --name demo"
    那么 退出码应该是 0
    当 我执行 "tnt box unpublish mybox demo"
    那么 退出码应该是 0
    并且 输出应该包含 Unpublished
    当 我用名字 demo.tnthub.app 连接网关并发送 "hello"
    那么 网关应该不接受这个连接

  # 盒子没了，名字也跟着没：一个通向不存在的盒子的名字比没有名字更糟。
  场景: 删除盒子发布也没了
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
    并且 我执行 "tnt box publish mybox 8080 --name demo"
    那么 退出码应该是 0
    当 我执行 "tnt box delete mybox"
    那么 退出码应该是 0
    当 我用名字 demo.tnthub.app 连接网关并发送 "hello"
    那么 网关应该不接受这个连接
