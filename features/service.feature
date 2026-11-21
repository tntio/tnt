# language: zh-CN
功能: 服务
  作为 tnt 的使用者
  我要把平台和机群代理装成常驻服务
  以便它们不用我盯着

  场景: 安装平台服务
    当 我执行 "tnt server service install"
    那么 退出码应该是 0
    并且 输出应该包含 Service tnt-server installed
    并且 输出应该包含 tnt-server.service

  场景: 安装机群服务
    假如 我已经登录了 token tok_abc
    并且 我创建了机群 team
    当 我执行 "tnt fleet service install --fleet team"
    那么 退出码应该是 0
    并且 输出应该包含 Service tnt-fleet installed
    并且 输出应该包含 tnt-fleet.service

  场景: 机群服务需要一个平台地址
    假如 我已经登录了 token tok_abc
    当 我用自动启动的平台执行 "tnt fleet service install"
    那么 退出码应该是 2
    并且 错误输出应该包含 needs a platform endpoint

  场景: 没装过的服务是停止状态
    当 我执行 "tnt server service status"
    那么 退出码应该是 0
    并且 输出应该包含 is not running

  场景: 停一个没在跑的服务不算错
    当 我执行 "tnt server service stop"
    那么 退出码应该是 0
    并且 输出应该包含 is not running

  场景: 服务命令不认识的动作
    当 我执行 "tnt server service frobnicate"
    那么 退出码应该是 2
    并且 错误输出应该包含 unknown action

  场景: 平台服务不接受 --fleet
    当 我执行 "tnt server service install --fleet team"
    那么 退出码应该是 2
    并且 错误输出应该包含 --fleet belongs to
