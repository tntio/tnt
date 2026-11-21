# language: zh-CN
功能: 认证
  作为 tnt 的使用者
  我要用 token 标识我的身份
  以便后续命令知道我在操作哪个账号

  场景: 不带 token 登录时平台新建一个
    当 我执行 "tnt auth login"
    那么 退出码应该是 0
    并且 输出应该包含当前系统用户
    并且 本地保存的 token 应该以 tnt_ 开头

  场景: 用已有的 token 登录
    假如 平台认识这个 token tok_abc
    当 我执行 "tnt auth login --token tok_abc"
    那么 退出码应该是 0
    并且 输出应该包含当前系统用户
    并且 本地保存的 token 应该是 tok_abc

  场景: 平台不认识的 token 会被拒绝
    当 我执行 "tnt auth login --token never_issued"
    那么 退出码应该是 1
    并且 错误输出应该包含 the token was rejected by the platform
    并且 本地没有保存 token

  场景: 同一个 token 永远是同一个用户
    假如 平台认识这个 token tok_abc
    当 我执行 "tnt auth login --token tok_abc"
    并且 我执行 "tnt auth whoami"
    那么 退出码应该是 0
    并且 输出应该包含当前系统用户

  场景: 没登录就执行 box 命令
    当 我执行 "tnt box create web"
    那么 退出码应该是 1
    并且 错误输出应该包含 not logged in

  场景: 登录之后不用再指定 endpoint
    假如 我已经登录了 token tok_abc
    并且 我创建了机群 team
    并且 我执行 "tnt auth login --token tok_abc"
    当 我不指定 endpoint 执行 "tnt box create web"
    那么 退出码应该是 0
    并且 输出应该包含 state=running

  场景: 查询当前身份
    假如 我已经登录了 token tok_abc
    当 我执行 "tnt auth whoami"
    那么 退出码应该是 0
    并且 输出应该包含当前系统用户

  场景: 登出后本地不再有 token
    假如 我已经登录了 token tok_abc
    当 我执行 "tnt auth logout"
    那么 退出码应该是 0
    并且 输出应该包含 Logged out
    并且 本地没有保存 token

  场景: 登出把发出去的证书一并吊销
    假如 我已经登录了 token tok_abc
    并且 token 可以换成客户端证书
    当 我执行 "tnt auth logout"
    那么 退出码应该是 0
    并且 刚刚换到的证书应该被吊销

  场景: 登出时平台连不上也要退出
    假如 我已经登录了 token tok_abc
    并且 token 可以换成客户端证书
    当 我执行 "tnt auth logout --endpoint http://127.0.0.1:1/api/v1"
    那么 退出码应该是 0
    并且 输出应该包含 Logged out
    并且 本地没有保存 token

  场景: 环境变量里的 token 优先于本地存的
    假如 我已经登录了 token tok_abc
    并且 平台认识这个 token tok_env
    并且 环境变量 TNT_TOKEN 是 tok_env
    当 我执行 "tnt auth whoami"
    那么 退出码应该是 0
    并且 本地保存的 token 应该是 tok_abc

  场景: 用户名由 token 决定，不同 token 不同账号
    假如 平台认识这个 token tok_aaa
    并且 平台认识这个 token tok_bbb
    当 我执行 "tnt auth login --token tok_aaa"
    并且 我执行 "tnt auth whoami --token tok_bbb"
    那么 退出码应该是 0
    并且 输出应该包含当前系统用户

  场景: 同一个系统用户的 token 是两个账号
    假如 平台认识这个 token tok_aaa
    并且 平台认识这个 token tok_bbb
    那么 token tok_aaa 和 token tok_bbb 是两个账号

  场景: 邮箱里不带 Windows 的域名前缀
    假如 我已经登录了 token tok_abc
    当 我执行 "tnt auth whoami"
    那么 退出码应该是 0
    并且 用户的邮箱应该以 @tnthub.local 结尾
    并且 用户的邮箱不应该包含 \
