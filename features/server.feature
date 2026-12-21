# language: zh-CN
功能: 平台 API 服务器
  作为 tnt 的使用者
  我要在本地跑一个平台 API 服务
  以便在没有平台的时候也能走真实的 HTTP 路径

  场景: 服务器提供平台 API
    假如 服务器配置为:
      """
      server:
        address: 127.0.0.1:0
      database:
        dsn: <state>
      """
    并且 我启动 "tnt server --config <dir>/server.yaml"
    那么 平台 API 服务器已就绪
    当 我清空输出
    并且 我执行 "tnt project create web"
    那么 退出码应该是 0
    并且 输出应该包含 Project web created
    当 我停止它

  场景: 通过服务器创建沙箱
    假如 服务器配置为:
      """
      server:
        address: 127.0.0.1:0
      database:
        dsn: <state>
      """
    并且 我启动 "tnt server --config <dir>/server.yaml"
    那么 平台 API 服务器已就绪
    当 我清空输出
    并且 我执行 "tnt project create web"
    并且 我执行 "tnt fleet create pool"
    并且 我执行 "tnt fleet join pool"
    并且 我给机群 pool 加一台机器
    并且 我执行 "tnt box create web"
    那么 退出码应该是 0
    并且 输出应该包含 Box web created
    并且 输出应该包含 state=running
    当 我停止它

  场景: 通过服务器列出沙箱
    假如 服务器配置为:
      """
      server:
        address: 127.0.0.1:0
      database:
        dsn: <state>
      """
    并且 我启动 "tnt server --config <dir>/server.yaml"
    那么 平台 API 服务器已就绪
    当 我清空输出
    并且 我执行 "tnt project create web"
    并且 我执行 "tnt fleet create pool"
    并且 我执行 "tnt fleet join pool"
    并且 我给机群 pool 加一台机器
    并且 我执行 "tnt box create web"
    并且 我清空输出
    并且 我执行 "tnt box list"
    那么 退出码应该是 0
    并且 输出应该包含 web
    并且 输出应该包含 running
    当 我停止它

  场景: 服务器拒绝没签名的请求
    假如 服务器配置为:
      """
      server:
        address: 127.0.0.1:0
      database:
        dsn: <state>
      """
    并且 我启动 "tnt server --config <dir>/server.yaml"
    那么 平台 API 服务器已就绪
    当 我清空输出
    并且 环境变量 TNT_PROJECT_KEY 是 enp6enp6enp6enp6enp6enp6enp6enp6enp6enp6eno
    并且 我执行 "tnt box list"
    那么 退出码应该是 1
    并且 错误输出应该包含 401
    当 我停止它

  场景: 服务器记录每个请求
    假如 服务器配置为:
      """
      server:
        address: 127.0.0.1:0
      database:
        dsn: <state>
      """
    并且 我启动 "tnt server --config <dir>/server.yaml"
    那么 平台 API 服务器已就绪
    当 我清空输出
    并且 我执行 "tnt project create web"
    那么 退出码应该是 0
    并且 错误输出应该包含 POST /api/v1/projects
    当 我停止它

  场景: 服务器记录失败的请求和 request_id
    假如 服务器配置为:
      """
      server:
        address: 127.0.0.1:0
      database:
        dsn: <state>
      """
    并且 我启动 "tnt server --config <dir>/server.yaml"
    那么 平台 API 服务器已就绪
    当 我清空输出
    并且 环境变量 TNT_PROJECT_KEY 是 enp6enp6enp6enp6enp6enp6enp6enp6enp6enp6eno
    并且 我执行 "tnt box list"
    那么 退出码应该是 1
    并且 错误输出应该包含 401
    并且 错误输出应该包含 err=unknown_project
    当 我停止它

  场景: 安静模式不记请求
    假如 服务器配置为:
      """
      server:
        address: 127.0.0.1:0
      database:
        dsn: <state>
      logging:
        requests: false
      """
    并且 我启动 "tnt server --config <dir>/server.yaml"
    那么 平台 API 服务器已就绪
    当 我清空输出
    并且 我执行 "tnt project create web"
    那么 退出码应该是 0
    并且 错误输出不应该包含 POST /api/v1/projects
    当 我停止它

  场景: 平台说出网关在哪里
    假如 服务器配置为:
      """
      server:
        address: 127.0.0.1:0
        gateway: 127.0.0.1:19443
      database:
        dsn: <state>
      """
    并且 我启动 "tnt server --config <dir>/server.yaml"
    那么 平台 API 服务器已就绪
    并且 输出应该包含 gateway: 127.0.0.1:19443
    当 我停止它

  场景: 网关的地址是告诉机器和客户端的
    假如 服务器配置为:
      """
      server:
        address: 127.0.0.1:0
      database:
        dsn: <state>
      """
    并且 我启动 "tnt server --config <dir>/server.yaml"
    那么 平台 API 服务器已就绪
    并且 输出应该包含 gateway: 127.0.0.1:8443
    当 我停止它

  场景: project 可以换成客户端证书
    假如 我有一个 project
    当 project 可以换成客户端证书

  场景: 服务器可以指定自己的状态数据库
    假如 服务器配置为:
      """
      server:
        address: 127.0.0.1:0
      database:
        dsn: <其他状态>
      """
    并且 我启动 "tnt server --config <dir>/server.yaml"
    那么 平台 API 服务器已就绪
    并且 输出应该包含 state database:
    当 我清空输出
    并且 我执行 "tnt project create web"
    那么 退出码应该是 0
    并且 状态数据库 <其他状态> 里有 project
    当 我停止它

  场景: 服务器限制 project 数量
    假如 服务器配置为:
      """
      server:
        address: 127.0.0.1:0
      database:
        dsn: <state>
      quotas:
        max_projects: 1
      """
    并且 我启动 "tnt server --config <dir>/server.yaml"
    那么 平台 API 服务器已就绪
    当 我清空输出
    并且 我执行 "tnt project create admin"
    那么 退出码应该是 0
    当 我清空输出
    并且 我执行 "tnt project create web"
    那么 退出码应该是 0
    当 我清空输出
    并且 我执行 "tnt project create third"
    那么 退出码应该是 1
    并且 错误输出应该包含 project_quota_exceeded
    当 我停止它

  场景: 服务器限制 block 数量和大小
    假如 服务器配置为:
      """
      server:
        address: 127.0.0.1:0
      database:
        dsn: <state>
      quotas:
        max_projects: 2
        max_blocks_per_project: 1
        max_block_size: 10M
      """
    并且 我启动 "tnt server --config <dir>/server.yaml"
    那么 平台 API 服务器已就绪
    当 我执行 "tnt project create admin"
    并且 我执行 "tnt project create web"
    并且 我执行 "tnt project use web"
    那么 退出码应该是 0
    当 我清空输出
    并且 我执行 "tnt block create data --size 10M"
    那么 退出码应该是 0
    当 我清空输出
    并且 我执行 "tnt block create more --size 1M"
    那么 退出码应该是 1
    并且 错误输出应该包含 block_quota_exceeded
    当 我清空输出
    并且 我执行 "tnt block resize data --size 20M"
    那么 退出码应该是 1
    并且 错误输出应该包含 block_size_exceeded
    当 我清空输出
    并且 我执行 "tnt project use admin"
    并且 我执行 "tnt block create big --size 20M"
    那么 退出码应该是 0
    当 我清空输出
    并且 我执行 "tnt block create big2 --size 20M"
    那么 退出码应该是 0
    当 我停止它
