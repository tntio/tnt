# language: zh-CN
#
# 远端平台 API 的行为。
#
# 平台 API 还没上线（https://tnthub.com/api/v1/ 全是 404），所以这些场景打的是
# 测试里的假 API。默认路径是本地数据（见 auth.feature / box.feature）；
# 这里验证的是「切到远端时」的那条路。

功能: 远端平台 API
  场景: 远端平台拒绝这个 token
    假如 我使用远端平台 API
    并且 平台 API 返回 401 和:
      """
      {"error":{"code":"invalid_token","message":"token rejected"}}
      """
    当 我执行 "tnt auth login --token bad"
    那么 退出码应该是 1
    并且 错误输出应该包含 the token was rejected by the platform
    并且 本地没有保存 token

  场景: 远端平台新建 token
    假如 我使用远端平台 API
    并且 平台 API 返回 200 和:
      """
      {"token":"tok_new","user":{"id":"u_9","login":"newuser"}}
      """
    当 我执行 "tnt auth login"
    那么 退出码应该是 0
    并且 输出应该包含 Logged in as newuser
    并且 本地保存的 token 应该是 tok_new

  场景: 远端平台返回错误信封时带上 request_id
    假如 我使用远端平台 API
    并且 平台 API 返回 404 和:
      """
      {"error":{"code":"project_not_found","message":"no such project","request_id":"req_2f8a41"}}
      """
    当 我执行 "tnt auth login --token bad"
    那么 退出码应该是 1
    并且 错误输出应该包含 project_not_found
    并且 错误输出应该包含 request_id=req_2f8a41

  场景: 远端平台创建沙箱
    假如 我使用远端平台 API
    并且 我已经登录了 token tok_abc
    并且 平台 API 返回 201 和:
      """
      {"id":"box_1","name":"web","state":"ready"}
      """
    当 我执行 "tnt box create web"
    那么 退出码应该是 0
    并且 输出应该包含 Box web created
    并且 输出应该包含 id=box_1

  场景: 远端平台列出沙箱
    假如 我使用远端平台 API
    并且 我已经登录了 token tok_abc
    并且 平台 API 返回 200 和:
      """
      {"boxes":[{"id":"box_1","name":"web","state":"ready"}]}
      """
    当 我执行 "tnt box list"
    那么 退出码应该是 0
    并且 输出应该包含 web
    并且 输出应该包含 box_1
    并且 平台 API 收到的路径应该是 /boxes

  场景: 远端平台用数组形式返回沙箱列表
    假如 我使用远端平台 API
    并且 我已经登录了 token tok_abc
    并且 平台 API 返回 200 和:
      """
      [{"id":"box_9","name":"api","state":"running"}]
      """
    当 我执行 "tnt box list"
    那么 退出码应该是 0
    并且 输出应该包含 api
    并且 输出应该包含 running

  场景: 远端网关收到正确的 SNI
    假如 我使用远端平台 API
    并且 我已经登录了 token tok_abc
    当 我执行 "tnt box ssh-proxy mybox"
    那么 退出码应该是 0
    并且 网关收到的 SNI 应该是 mybox.tnthub.app

  场景: 远端网关收到正确的请求帧
    假如 我使用远端平台 API
    并且 我已经登录了 token tok_abc
    当 我执行 "tnt box ssh-proxy mybox 2222"
    那么 退出码应该是 0
    并且 网关收到的请求应该包含 port=2222
    并且 网关收到的请求应该包含 token=tok_abc
