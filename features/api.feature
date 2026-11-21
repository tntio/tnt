# language: zh-CN
#
# 客户端和平台 API 之间的契约。
#
# 这里用假服务来控制平台的回答 —— 目的是钉住客户端这一侧：它调了哪些路径、
# 它怎么读错误。真正跑起来的服务端行为在 server.feature 里。
#
# 平台 API 还没上线（https://tnthub.com/api/v1/ 全是 404），所以这些场景打的是
# 测试里的假 API。

功能: 平台 API 契约
  场景: 平台拒绝这个 token
    假如 平台 API 由假服务应答
    并且 平台 API 返回 401 和:
      """
      {"error":{"code":"invalid_token","message":"token rejected"}}
      """
    当 我执行 "tnt auth login --token bad"
    那么 退出码应该是 1
    并且 错误输出应该包含 the token was rejected by the platform
    并且 本地没有保存 token

  场景: 平台新建 token
    假如 平台 API 由假服务应答
    并且 平台 API 返回 200 和:
      """
      {"token":"tok_new","user":{"id":"u_9","login":"newuser"}}
      """
    当 我执行 "tnt auth login"
    那么 退出码应该是 0
    并且 输出应该包含 Logged in as newuser
    并且 本地保存的 token 应该是 tok_new

  场景: 平台返回错误信封时带上 request_id
    假如 平台 API 由假服务应答
    并且 平台 API 返回 404 和:
      """
      {"error":{"code":"project_not_found","message":"no such project","request_id":"req_2f8a41"}}
      """
    当 我执行 "tnt auth login --token bad"
    那么 退出码应该是 1
    并且 错误输出应该包含 project_not_found
    并且 错误输出应该包含 request_id=req_2f8a41

  场景: 平台创建沙箱
    假如 平台 API 由假服务应答
    并且 我已经登录了 token tok_abc
    并且 平台 API 返回 201 和:
      """
      {"id":"box_1","name":"web","state":"ready"}
      """
    当 我执行 "tnt box create web"
    那么 退出码应该是 0
    并且 输出应该包含 Box web created
    并且 输出应该包含 id=box_1

  场景: 平台用数组形式返回沙箱列表
    假如 平台 API 由假服务应答
    并且 我已经登录了 token tok_abc
    并且 平台 API 返回 200 和:
      """
      [{"id":"box_9","name":"api","state":"running"}]
      """
    当 我执行 "tnt box list"
    那么 退出码应该是 0
    并且 输出应该包含 api
    并且 输出应该包含 running

  场景: 网关收到正确的 SNI
    假如 平台 API 由假服务应答
    并且 我已经登录了 token tok_abc
    当 我执行 "tnt box ssh-proxy mybox"
    那么 退出码应该是 0
    并且 网关收到的 SNI 应该是 pub-test.tnthub.app

  场景: 网关收到正确的请求帧
    假如 平台 API 由假服务应答
    并且 我已经登录了 token tok_abc
    当 我执行 "tnt box ssh-proxy mybox 2222"
    那么 退出码应该是 0
    并且 网关收到的请求应该包含 port=2222
    并且 网关收到的请求不应该包含 token

  场景: 网关靠客户端证书认人
    假如 平台 API 由假服务应答
    并且 我已经登录了 token tok_abc
    当 我执行 "tnt box ssh-proxy mybox"
    那么 退出码应该是 0
    并且 网关收到的客户端证书应该是 u_test
