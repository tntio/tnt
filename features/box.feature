# language: zh-CN
功能: 沙箱
  作为 tnt 的使用者
  我要能创建沙箱并连进去
  以便在远端的环境里工作

  场景: 创建沙箱
    假如 我有一个 project
    并且 我创建了机群 pool
    当 我执行 "tnt box create web"
    那么 退出码应该是 0
    并且 输出应该包含 Box web created
    并且 输出应该包含 state=running

  场景: 同名沙箱可以再创建一个
    假如 我有一个 project
    并且 我已经创建了沙箱 web
    当 我执行 "tnt box create web"
    那么 退出码应该是 0
    并且 输出应该包含 Box web created
    并且 输出应该包含 id=box_

  场景: 手动启动沙箱
    假如 我有一个 project
    并且 我已经创建了沙箱 web
    当 我执行 "tnt box stop web"
    并且 我执行 "tnt box start web"
    那么 退出码应该是 0
    并且 输出应该包含 Box web started
    并且 输出应该包含 state=running

  场景: 手动停止沙箱
    假如 我有一个 project
    并且 我已经创建了沙箱 web
    当 我执行 "tnt box stop web"
    那么 退出码应该是 0
    并且 输出应该包含 Box web stopped
    并且 输出应该包含 state=suspend

  场景: 已经在跑的沙箱不用再启动
    假如 我有一个 project
    并且 我已经创建了沙箱 web
    当 我执行 "tnt box start web"
    那么 退出码应该是 0
    并且 输出应该包含 already running

  场景: 已经在睡的沙箱不用再停
    假如 我有一个 project
    并且 我已经创建了沙箱 web
    并且 我执行 "tnt box stop web"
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
    并且 我已经创建了沙箱 web
    并且 我已经创建了沙箱 api
    当 我执行 "tnt box list"
    那么 退出码应该是 0
    并且 输出应该包含 NAME
    并且 输出应该包含 STATE
    并且 输出应该包含 web
    并且 输出应该包含 api
    并且 输出应该包含 running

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
    并且 我已经创建了沙箱 web
    当 我执行 "tnt box list --json"
    那么 退出码应该是 0
    并且 输出应该包含 "name": "web"
    并且 输出应该包含 "state": "running"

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
    并且 错误输出应该包含 expected exactly one box

  场景: 沙箱列表不接受参数
    假如 我有一个 project
    当 我执行 "tnt box list web"
    那么 退出码应该是 2
    并且 错误输出应该包含 expected no arguments

  场景: 没有 project 时也能列沙箱
    当 我执行 "tnt box list"
    那么 退出码应该是 0
    并且 本地保存的 project id 应该以 prj_ 开头

  场景: 沙箱名字必须是合法的域名标签
    假如 我有一个 project
    当 我执行 "tnt box create My_Box"
    那么 退出码应该是 2
    并且 错误输出应该包含 lowercase letters

  场景: 沙箱名字不能为空
    假如 我有一个 project
    当 我执行 "tnt box create"
    那么 退出码应该是 2
    并且 错误输出应该包含 expected exactly one box

  场景: box 命令不再认 --token
    假如 我有一个 project
    当 我执行 "tnt box create web --token tok_abc"
    那么 退出码应该是 2
    并且 错误输出应该包含 unknown flag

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
    当 我执行 "tnt box port-forward ghost 18081:80"
    那么 退出码应该是 1
    并且 错误输出应该包含 box_not_found

  场景: ssh 代理把字节原样传过去
    假如 平台 API 由假服务应答
    并且 我有一个 project
    并且 我的标准输入是 "hello"
    当 我执行 "tnt box ssh-proxy mybox"
    那么 退出码应该是 0
    并且 输出应该包含 hello

  场景: ssh 代理到不存在的沙箱会失败
    假如 平台 API 由假服务应答
    并且 我有一个 project
    并且 平台 API 返回 404 和:
      """
      {"error":{"code":"box_not_found","message":"box \"ghost\" does not exist"}}
      """
    当 我执行 "tnt box ssh-proxy ghost"
    那么 退出码应该是 1
    并且 错误输出应该包含 box_not_found

  场景: 别人的沙箱连不进去
    假如 平台 API 由假服务应答
    并且 我有一个 project
    并且 平台 API 返回 403 和:
      """
      {"error":{"code":"box_forbidden","message":"that box is not yours"}}
      """
    当 我用另一个 project 执行 "tnt box ssh-proxy mybox"
    那么 退出码应该是 1
    并且 错误输出应该包含 box_forbidden
