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
  # 配置里记的是平台的裸地址，但请求还是打在 API 前缀下 —— 前缀是产品的事，
  # 用户只负责说平台在哪。
  场景: 请求打在 API 前缀下
    假如 我有一个 project
    并且 平台 API 由假服务应答
    并且 平台 API 返回 200 和:
      """
      []
      """
    当 我执行 "tnt box list"
    那么 退出码应该是 0
    并且 平台 API 收到的原始路径应该是 /api/v1/boxes

  场景: 平台拒绝这个签名
    假如 我有一个 project
    并且 平台 API 由假服务应答
    并且 平台 API 返回 401 和:
      """
      {"error":{"code":"invalid_signature","message":"signature rejected"}}
      """
    当 我执行 "tnt box list"
    那么 退出码应该是 1
    并且 错误输出应该包含 invalid_signature
    并且 错误输出应该包含 the platform rejected the signature

  场景: 平台新建 project
    假如 平台 API 由假服务应答
    并且 平台 API 返回 201 和:
      """
      {"id":"prj_42N2UBNA52E7W","name":"newproj","public_key":"FaHn7mAXbqdNlg96f9CIwU5cc9b6S4NRRGoq7Avxmlg"}
      """
    当 我执行 "tnt project create newproj"
    那么 退出码应该是 0
    并且 输出应该包含 Project newproj created
    并且 本地保存的 project id 应该是 prj_42N2UBNA52E7W

  场景: 平台返回错误信封时带上 request_id
    假如 我有一个 project
    并且 平台 API 由假服务应答
    并且 平台 API 返回 404 和:
      """
      {"error":{"code":"project_not_found","message":"no such project","request_id":"req_2f8a41"}}
      """
    当 我执行 "tnt box list"
    那么 退出码应该是 1
    并且 错误输出应该包含 project_not_found
    并且 错误输出应该包含 request_id=req_2f8a41

  场景: 平台创建沙箱
    假如 我有一个 project
    并且 平台 API 由假服务应答
    并且 平台 API 返回 201 和:
      """
      {"id":"box_1","name":"web","state":"ready"}
      """
    当 我执行 "tnt box create web"
    那么 退出码应该是 0
    并且 输出应该包含 Box web created
    并且 输出应该包含 id=box_1

  场景: 平台用数组形式返回沙箱列表
    假如 我有一个 project
    并且 平台 API 由假服务应答
    并且 平台 API 返回 200 和:
      """
      [{"id":"box_9","name":"api","state":"running"}]
      """
    当 我执行 "tnt box list"
    那么 退出码应该是 0
    并且 输出应该包含 api
    并且 输出应该包含 running

  场景: 网关收到正确的 SNI
    假如 我有一个 project
    并且 平台 API 由假服务应答
    当 我启动 "tnt box port-forward mybox 18093:80"
    并且 我连接到 127.0.0.1:18093 并发送 "GET / HTTP/1.0\n\n"
    那么 网关收到的 SNI 应该是 pub-test.tnthub.app
    当 我停止它

  场景: 网关不需要请求帧
    假如 我有一个 project
    并且 平台 API 由假服务应答
    当 我启动 "tnt box port-forward mybox 18094:2222"
    并且 我连接到 127.0.0.1:18094 并发送 "GET / HTTP/1.0\n\n"
    那么 网关收到的请求应该包含 GET / HTTP/1.0
    并且 网关收到的请求不应该包含 port=
    并且 网关收到的请求不应该包含 project 的私钥
    当 我停止它

  场景: 网关靠客户端证书认人
    假如 我有一个 project
    并且 平台 API 由假服务应答
    当 我启动 "tnt box port-forward mybox 18095:80"
    并且 我连接到 127.0.0.1:18095 并发送 "GET / HTTP/1.0\n\n"
    那么 网关收到的客户端证书应该是 prj_test
    当 我停止它
