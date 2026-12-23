# language: zh-CN
功能: 沙箱
  作为 tnt 的使用者
  我要能创建沙箱并连进去
  以便在远端的环境里工作

  场景: 创建沙箱
    假如 我有一个 project
    并且 我有权限使用机群 pool
    并且 我把机器接入机群 pool
    并且 我启动 "tnt fleet node --sandbox stub"
    并且 节点已经连上平台
    当 我执行 "tnt box create web"
    那么 退出码应该是 0
    并且 输出应该包含 Box web created
    并且 沙箱 web 的状态应该是 running
    当 我停止它

  场景: 同名沙箱可以再创建一个
    假如 我有一个 project
    并且 我已经创建了沙箱 web
    当 我执行 "tnt box create web"
    那么 退出码应该是 0
    并且 输出应该包含 Box web created
    并且 输出应该包含 id=box_

  场景: 手动启动沙箱
    假如 我有一个 project
    并且 我有权限使用机群 pool
    并且 我把机器接入机群 pool
    并且 我启动 "tnt fleet node --sandbox stub"
    并且 节点已经连上平台
    并且 我执行 "tnt box create web"
    并且 我清空输出
    当 我执行 "tnt box stop web"
    并且 沙箱 web 的状态应该是 suspend
    并且 我执行 "tnt box start web"
    那么 退出码应该是 0
    并且 输出应该包含 Box web started
    并且 输出应该包含 state=starting
    并且 沙箱 web 的状态应该是 running
    当 我停止它

  场景: 手动停止沙箱
    假如 我有一个 project
    并且 我有权限使用机群 pool
    并且 我把机器接入机群 pool
    并且 我启动 "tnt fleet node --sandbox stub"
    并且 节点已经连上平台
    并且 我执行 "tnt box create web"
    并且 我清空输出
    当 我执行 "tnt box stop web"
    那么 退出码应该是 0
    并且 输出应该包含 Box web stopped
    并且 输出应该包含 state=stopping
    并且 沙箱 web 的状态应该是 suspend
    当 我停止它

  场景: 已经在跑的沙箱不用再启动
    假如 我有一个 project
    并且 我有权限使用机群 pool
    并且 我把机器接入机群 pool
    并且 我启动 "tnt fleet node --sandbox stub"
    并且 节点已经连上平台
    并且 我执行 "tnt box create web"
    并且 沙箱 web 的状态应该是 running
    当 我清空输出
    并且 我执行 "tnt box start web"
    那么 退出码应该是 0
    并且 输出应该包含 already running
    当 我停止它

  场景: 已经在睡的沙箱不用再停
    假如 我有一个 project
    并且 我已经创建了沙箱 web
    并且 我执行 "tnt box stop web"
    并且 沙箱 web 的状态应该是 suspend
    当 我执行 "tnt box stop web"
    那么 退出码应该是 0
    并且 输出应该包含 already asleep

  场景: 沙箱可以用 id 指名
    假如 我有一个 project
    并且 我已经创建了沙箱 web
    并且 我记下沙箱 web 的 id
    当 我执行 "tnt box events 记下的沙箱 id"
    那么 退出码应该是 0
    并且 输出应该包含 created

  场景: 指名不存在的沙箱会报错
    假如 我有一个 project
    当 我执行 "tnt box start ghost"
    那么 退出码应该是 1
    并且 错误输出应该包含 no box matches

  场景: 列出已有的沙箱
    假如 我有一个 project
    并且 我有权限使用机群 pool
    并且 我把机器接入机群 pool
    并且 我启动 "tnt fleet node --sandbox stub"
    并且 节点已经连上平台
    并且 我执行 "tnt box create web"
    并且 我执行 "tnt box create api"
    并且 沙箱 web 的状态应该是 running
    当 我执行 "tnt box list"
    那么 退出码应该是 0
    并且 输出应该包含 NAME
    并且 输出应该包含 STATE
    并且 输出应该包含 web
    并且 输出应该包含 api
    并且 输出应该包含 running
    当 我停止它

  场景: 没有沙箱时列出空列表
    假如 我有一个 project
    当 我执行 "tnt box list"
    那么 退出码应该是 0
    并且 输出应该包含 No boxes found

  场景: 只列出自己拥有的沙箱
    假如 我有一个 project
    并且 我已经创建了沙箱 mine
    并且 我用另一个 project 创建了沙箱 theirs
    当 我执行 "tnt box list"
    那么 退出码应该是 0
    并且 输出应该包含 mine
    并且 输出不应该包含 theirs

  场景: 沙箱列表可以输出 JSON
    假如 我有一个 project
    并且 我有权限使用机群 pool
    并且 我把机器接入机群 pool
    并且 我启动 "tnt fleet node --sandbox stub"
    并且 节点已经连上平台
    并且 我执行 "tnt box create web"
    并且 沙箱 web 的状态应该是 running
    当 我执行 "tnt box list --json"
    那么 退出码应该是 0
    并且 输出应该包含 "name": "web"
    并且 输出应该包含 "state": "running"
    当 我停止它

  场景: 沙箱的事件
    假如 我有一个 project
    并且 我已经创建了沙箱 web
    当 我执行 "tnt box events web"
    那么 退出码应该是 0
    并且 输出应该包含 WHEN
    并且 输出应该包含 KIND
    并且 输出应该包含 created
    并且 输出应该包含 the box was created

  场景: 沙箱的事件可以输出 JSON
    假如 我有一个 project
    并且 我已经创建了沙箱 web
    当 我执行 "tnt box events web --json"
    那么 退出码应该是 0
    并且 输出应该包含 "kind": "created"

  场景: 不存在的沙箱没有事件
    假如 我有一个 project
    当 我执行 "tnt box events ghost"
    那么 退出码应该是 1
    并且 错误输出应该包含 no box matches

  场景: 没人连着的沙箱没有连接
    假如 我有一个 project
    并且 我已经创建了沙箱 web
    当 我执行 "tnt box connections web"
    那么 退出码应该是 0
    并且 输出应该包含 Nobody is connected

  场景: 不存在的沙箱没有连接
    假如 我有一个 project
    当 我执行 "tnt box connections ghost"
    那么 退出码应该是 1
    并且 错误输出应该包含 no box matches

  场景: 沙箱事件需要一个名字
    假如 我有一个 project
    当 我执行 "tnt box events"
    那么 退出码应该是 2
    并且 错误输出应该包含 expected exactly one box name

  场景: 沙箱列表不接受参数
    假如 我有一个 project
    当 我执行 "tnt box list web"
    那么 退出码应该是 2
    并且 错误输出应该包含 expected no arguments

  场景: 没有 project 时也能列沙箱
    当 我执行 "tnt box list"
    那么 退出码应该是 0
    并且 本地保存的 project id 应该以 prj_ 开头

  场景: 沙箱名字不必是域名标签
    假如 我有一个 project
    并且 我有权限使用机群 pool
    当 我执行 "tnt box create My_Box"
    那么 退出码应该是 0
    并且 输出应该包含 Box My_Box created

  场景: 沙箱名字不能为空
    假如 我有一个 project
    当 我执行 "tnt box create"
    那么 退出码应该是 2
    并且 错误输出应该包含 expected exactly one box name

  场景: 端口转发用 LOCAL:REMOTE 语法
    假如 平台 API 由假服务应答
    并且 我有一个 project
    当 我启动 "tnt box port-forward mybox 8080:80"
    那么 输出应该包含 Forwarding from 127.0.0.1:8080 -> mybox:80

  场景: 端口转发省略本地端口时自动分配
    假如 平台 API 由假服务应答
    并且 我有一个 project
    当 我启动 "tnt box port-forward mybox :80"
    那么 输出应该包含 -> mybox:80

  场景: 端口转发只写远端端口时本地端口相同
    假如 平台 API 由假服务应答
    并且 我有一个 project
    当 我启动 "tnt box port-forward mybox 9000"
    那么 输出应该包含 Forwarding from 127.0.0.1:9000 -> mybox:9000

  场景: 端口映射写法非法时报错
    假如 我有一个 project
    当 我执行 "tnt box port-forward mybox 8080:"
    那么 退出码应该是 2
    并且 错误输出应该包含 invalid port mapping

  场景: 端口转发把请求送到 box
    假如 平台 API 由假服务应答
    并且 我有一个 project
    当 我启动 "tnt box port-forward mybox 18080:80"
    并且 我连接到 127.0.0.1:18080 并发送 "GET / HTTP/1.0\n\n"
    那么 我应该收到包含 GET / HTTP/1.0
    当 我停止它

  场景: 平台拒绝给不存在的沙箱发 publish
    假如 平台 API 由假服务应答
    并且 我有一个 project
    并且 平台 API 返回 404 和:
      """
      {"error":{"code":"box_not_found","message":"box \"ghost\" does not exist"}}
      """
    当 我执行 "tnt box port-forward ghost 18082:80"
    那么 退出码应该是 1
    并且 错误输出应该包含 box_not_found

  # 公开端口和端口转发不是一回事：
  #
  #   port-forward  是自己的本地端口，要 tnt 客户端活着，还要客户端证书；
  #   publish       是给公网的，CLI 退出以后名字还在，连接不需要证书。
  #
  # 名字不是凭证。publish 的意思就是“我确认它可以公开访问”；名字只用来
  # 找 publish，不用来鉴权。
  #
  # 发布不启动盒子：node 在跑这个盒子就注册，没在跑就只留名字；第一次
  # 公网连接才唤醒它。公网那一段在 gateway.feature 里。
  场景: 发布一个端口
    假如 我有一个 project
    并且 我已经创建了沙箱 web
    当 我执行 "tnt box publish web 8080"
    那么 退出码应该是 0
    并且 输出应该包含 Published
    并且 输出应该包含 https://
    并且 输出应该包含 .tnthub.app
    并且 输出应该包含 web:8080

  场景: 发布的名字可以自己取
    假如 我有一个 project
    并且 我已经创建了沙箱 web
    当 我执行 "tnt box publish web 8080 --name demo"
    那么 退出码应该是 0
    并且 输出应该包含 https://demo.tnthub.app

  场景: 发布的名字是全局的
    假如 我有一个 project
    并且 我有权限使用机群 pool
    并且 我已经创建了沙箱 web
    并且 我执行 "tnt box publish web 8080 --name demo"
    并且 我有另一个 project
    并且 平台把 project other 加进机群 pool
    并且 另一个 project 创建了沙箱 theirs
    当 我用另一个 project 执行 "tnt box publish theirs 9090 --name demo"
    那么 退出码应该是 1
    并且 错误输出应该包含 already published

  场景: 平台保留的名字不能发布
    假如 我有一个 project
    并且 我已经创建了沙箱 web
    当 我执行 "tnt box publish web 8080 --name www"
    那么 退出码应该是 1
    并且 错误输出应该包含 reserved

  场景: 发布的名字必须是 DNS 标签
    假如 我有一个 project
    并且 我已经创建了沙箱 web
    当 我执行 "tnt box publish web 8080 --name Demo"
    那么 退出码应该是 2
    并且 错误输出应该包含 lowercase letters, digits and hyphens

  场景: 列出盒子发布的端口
    假如 我有一个 project
    并且 我已经创建了沙箱 web
    并且 我执行 "tnt box publish web 8080 --name api"
    并且 我执行 "tnt box publish web 9090 --name metrics"
    当 我执行 "tnt box publish list web"
    那么 退出码应该是 0
    并且 输出应该包含 NAME
    并且 输出应该包含 PORT
    并且 输出应该包含 api
    并且 输出应该包含 8080
    并且 输出应该包含 https://metrics.tnthub.app

  场景: 没有发布时列表是空的
    假如 我有一个 project
    并且 我已经创建了沙箱 web
    当 我执行 "tnt box publish list web"
    那么 退出码应该是 0
    并且 输出应该包含 No publishes found

  场景: 取消发布
    假如 我有一个 project
    并且 我已经创建了沙箱 web
    并且 我执行 "tnt box publish web 8080 --name demo"
    当 我执行 "tnt box unpublish web demo"
    那么 退出码应该是 0
    并且 输出应该包含 Unpublished
    当 我执行 "tnt box publish list web"
    那么 输出应该包含 No publishes found

  场景: 发布不启动睡着的盒子
    假如 我有一个 project
    并且 我已经创建了沙箱 web
    并且 我执行 "tnt box stop web"
    那么 沙箱 web 的状态应该是 suspend
    当 我执行 "tnt box publish web 8080 --name demo"
    那么 退出码应该是 0
    并且 输出应该包含 https://demo.tnthub.app
    并且 沙箱 web 的状态应该是 suspend

  场景: 停掉盒子发布还在
    假如 我有一个 project
    并且 我已经创建了沙箱 web
    并且 我执行 "tnt box publish web 8080 --name demo"
    当 我执行 "tnt box stop web"
    那么 沙箱 web 的状态应该是 suspend
    并且 我执行 "tnt box publish list web"
    那么 输出应该包含 demo

  场景: 别人不能取消我的发布
    假如 我有一个 project
    并且 我已经创建了沙箱 web
    并且 我执行 "tnt box publish web 8080 --name demo"
    并且 我有另一个 project
    当 我用另一个 project 执行 "tnt box unpublish web demo"
    那么 退出码应该是 1
    并且 错误输出应该包含 no box matches
