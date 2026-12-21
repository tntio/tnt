# language: zh-CN
功能: 命令行的全局约定
  作为 tnt 的使用者
  我要命令行行为是稳定的
  以便在脚本里组合使用

  场景: 打印版本号
    当 我执行 "tnt version"
    那么 退出码应该是 0
    并且 输出应该包含 tnt

  场景: 版本号也可以当标志给
    当 我执行 "tnt --version"
    那么 退出码应该是 0
    并且 输出应该包含 tnt

  场景: 打印帮助
    当 我执行 "tnt help"
    那么 退出码应该是 0
    并且 输出应该包含 tnt box
    并且 输出应该包含 tnt project
    并且 输出应该包含 tnt server

  场景: 子命令有自己的帮助
    当 我执行 "tnt box --help"
    那么 退出码应该是 0
    并且 输出应该包含 tnt box port-forward
    当 我执行 "tnt box create --help"
    那么 退出码应该是 0
    并且 输出应该包含 tnt box create <box-name>
    当 我执行 "tnt box create web --help"
    那么 退出码应该是 0
    并且 输出应该包含 tnt box create <box-name>
    并且 输出不应该包含 Box web created

  场景: 未知命令给出用法
    当 我执行 "tnt frobnicate"
    那么 退出码应该是 2
    并且 错误输出应该包含 unknown command

  场景: 打错命令时 --help 也不装作认识它
    当 我执行 "tnt serever --help"
    那么 退出码应该是 2
    并且 错误输出应该包含 unknown command "serever"

  场景: help 可以跟在命令后面
    当 我执行 "tnt server help"
    那么 退出码应该是 0
    并且 输出应该包含 tnt server

  场景: 组里没有的子命令 --help 也报错
    当 我执行 "tnt box frobnicate --help"
    那么 退出码应该是 2
    并且 错误输出应该包含 unknown subcommand "frobnicate"

  场景: 未知子命令
    当 我执行 "tnt box frobnicate"
    那么 退出码应该是 2
    并且 错误输出应该包含 unknown subcommand

  场景: 不带命令时给出用法
    当 我执行 "tnt"
    那么 退出码应该是 2
    并且 错误输出应该包含 Usage:

  场景: 未知选项
    当 我执行 "tnt box create web --nope"
    那么 退出码应该是 2
    并且 错误输出应该包含 unknown flag

  场景: box 命令不接受 --addr
    当 我执行 "tnt box create web --addr 127.0.0.1:9"
    那么 退出码应该是 2
    并且 错误输出应该包含 --addr belongs to `tnt gateway`

  场景: project 命令不接受 --state
    当 我执行 "tnt project current --state /tmp/x.json"
    那么 退出码应该是 2
    并且 错误输出应该包含 --state belongs to `tnt gateway`

  场景: server 命令不接受参数
    当 我执行 "tnt server extra"
    那么 退出码应该是 2
    并且 错误输出应该包含 expected no arguments

  场景: server 命令拒绝未知选项
    当 我执行 "tnt server --nope"
    那么 退出码应该是 2
    并且 错误输出应该包含 unknown flag

  场景: 输出格式只认 text 和 json
    当 我执行 "tnt box list --output xml"
    那么 退出码应该是 2
    并且 错误输出应该包含 --output must be text or json

  场景: server 没写 --config 时读默认配置文件
    当 我执行 "tnt server"
    那么 退出码应该是 2
    并且 错误输出应该包含 configuration file

  场景: server 的选项只认配置文件
    当 我执行 "tnt server --addr 127.0.0.1:9"
    那么 退出码应该是 2
    并且 错误输出应该包含 configuration file

  场景: server 配置拒绝不认识的字段
    假如 服务器配置为:
      """
      server:
        address: 127.0.0.1:0
        not_a_field: true
      """
    当 我执行 "tnt server --config <dir>/server.yaml"
    那么 退出码应该是 2
    并且 错误输出应该包含 not_a_field

  场景: server 命令的监听地址不合法
    假如 服务器配置为:
      """
      server:
        address: not-an-address
      database:
        dsn: <state>
      """
    当 我执行 "tnt server --config <dir>/server.yaml"
    那么 退出码应该是 1
    并且 错误输出应该包含 listen on
