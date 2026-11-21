# language: zh-CN
功能: 平台 API 服务器
  作为 tnt 的使用者
  我要在本地跑一个平台 API 服务
  以便在没有平台的时候也能走真实的 HTTP 路径

  场景: 服务器提供平台 API
    假如 我启动 "tnt server --addr 127.0.0.1:0"
    那么 平台 API 服务器已就绪
    当 我清空输出
    并且 我执行 "tnt auth login"
    那么 退出码应该是 0
    并且 输出应该包含 Logged in as
    当 我停止它

  场景: 通过服务器创建沙箱
    假如 我启动 "tnt server --addr 127.0.0.1:0"
    那么 平台 API 服务器已就绪
    当 我清空输出
    并且 我执行 "tnt auth login"
    并且 我执行 "tnt fleet create team"
    并且 我给机群 team 加一台机器
    并且 我执行 "tnt box create web"
    那么 退出码应该是 0
    并且 输出应该包含 Box web created
    并且 输出应该包含 state=ready
    当 我停止它

  场景: 通过服务器列出沙箱
    假如 我启动 "tnt server --addr 127.0.0.1:0"
    那么 平台 API 服务器已就绪
    当 我清空输出
    并且 我执行 "tnt auth login"
    并且 我执行 "tnt fleet create team"
    并且 我给机群 team 加一台机器
    并且 我执行 "tnt box create web"
    并且 我清空输出
    并且 我执行 "tnt box list"
    那么 退出码应该是 0
    并且 输出应该包含 web
    并且 输出应该包含 ready
    当 我停止它

  场景: 服务器拒绝没登录的请求
    假如 我启动 "tnt server --addr 127.0.0.1:0"
    那么 平台 API 服务器已就绪
    当 我清空输出
    并且 我执行 "tnt box create web"
    那么 退出码应该是 1
    并且 错误输出应该包含 not logged in
    当 我停止它

  场景: 服务器拒绝没见过的 token
    假如 我启动 "tnt server --addr 127.0.0.1:0"
    那么 平台 API 服务器已就绪
    当 我清空输出
    并且 我执行 "tnt auth login --token bogus"
    那么 退出码应该是 1
    并且 错误输出应该包含 the token was rejected by the platform
    当 我停止它

  场景: 不指定 endpoint 时客户端自己起一个平台
    当 我用自动启动的平台执行 "tnt auth login"
    那么 退出码应该是 0
    并且 输出应该包含 Logged in as
    并且 本地保存的 token 应该以 tnt_ 开头

  场景: 自动启动的平台也能建沙箱
    当 我用自动启动的平台执行 "tnt auth login"
    并且 我用自动启动的平台执行 "tnt fleet create team"
    并且 我给机群 team 加一台机器
    并且 我用自动启动的平台执行 "tnt box create web"
    那么 退出码应该是 0
    并且 输出应该包含 Box web created

  场景: 服务器记录每个请求
    假如 我启动 "tnt server --addr 127.0.0.1:0"
    那么 平台 API 服务器已就绪
    当 我清空输出
    并且 我执行 "tnt auth login"
    那么 退出码应该是 0
    并且 错误输出应该包含 POST /api/v1/auth/tokens
    并且 错误输出应该包含 user=joshua
    当 我停止它

  场景: 服务器记录失败的请求和 request_id
    假如 我启动 "tnt server --addr 127.0.0.1:0"
    那么 平台 API 服务器已就绪
    当 我清空输出
    并且 我执行 "tnt auth login --token never-issued"
    那么 退出码应该是 1
    并且 错误输出应该包含 401
    并且 错误输出应该包含 err=invalid_token
    当 我停止它
