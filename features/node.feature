# language: zh-CN
功能: 入网
  作为 tnt 的使用者
  我要把这台机器接进一个机群
  以便平台知道有哪些机器可以跑沙箱

  场景: 机器接入机群
    假如 我已经登录了 token tok_abc
    并且 我创建了机群 team
    当 我执行 "tnt fleet connect --fleet team"
    那么 退出码应该是 0
    并且 输出应该包含 Connected to fleet team as node

  场景: 接入用的是账号自己的 token
    假如 我已经登录了 token tok_abc
    并且 我创建了机群 team
    当 我执行 "tnt fleet connect --fleet team"
    那么 退出码应该是 0
    并且 输出应该包含 node nod_
    并且 本地记下了机群 team

  场景: 没登录就没有接入这回事
    当 我执行 "tnt fleet connect --fleet team"
    那么 退出码应该是 2
    并且 错误输出应该包含 unknown command

  场景: 接入不存在的机群会被拒绝
    假如 我已经登录了 token tok_abc
    当 我执行 "tnt fleet connect --fleet ghost"
    那么 退出码应该是 1
    并且 错误输出应该包含 does not exist

  场景: 机器说得出箱子放在哪
    假如 我已经登录了 token tok_abc
    并且 我创建了机群 team
    当 我执行 "tnt fleet connect --fleet team"
    那么 退出码应该是 0
    并且 输出应该包含 The boxes live in

  场景: 机器知道自己的目录是不是共享的
    假如 我已经登录了 token tok_abc
    并且 我创建了机群 team
    并且 我把机器接入机群 team
    当 我启动 "tnt fleet node --sandbox stub"
    那么 输出应该包含 this machine's own disk
    当 我停止它

  场景: 节点知道机群的规矩
    假如 我已经登录了 token tok_abc
    并且 我执行 "tnt fleet create team --idle-minutes 5"
    并且 我把机器接入机群 team
    当 我启动 "tnt fleet node --sandbox stub"
    那么 错误输出最终应该包含 "sleep after 5 idle minutes"
    当 我停止它

  场景: 节点连上平台就是就绪的
    假如 我已经登录了 token tok_abc
    并且 我创建了机群 team
    并且 我把机器接入机群 team
    当 我启动 "tnt fleet node --sandbox stub"
    那么 机群 team 里的节点状态应该是 ready
    当 我停止它

  场景: 节点断开就是掉线的
    假如 我已经登录了 token tok_abc
    并且 我创建了机群 team
    并且 我把机器接入机群 team
    当 我启动 "tnt fleet node --sandbox stub"
    并且 机群 team 里的节点状态应该是 ready
    当 我停止它
    那么 机群 team 里的节点状态应该是 lost

  场景: 节点命令需要一个平台地址
    假如 我已经登录了 token tok_abc
    当 我用自动启动的平台执行 "tnt fleet node --sandbox stub"
    那么 退出码应该是 2
    并且 错误输出应该包含 needs a platform endpoint

  场景: 没入网的机器不能当节点
    假如 我已经登录了 token tok_abc
    当 我执行 "tnt fleet node --sandbox stub"
    那么 退出码应该是 1
    并且 错误输出应该包含 not connected to a fleet

  场景: 重复接入还是同一台机器
    假如 我已经登录了 token tok_abc
    并且 我创建了机群 team
    当 重复接入机群 team 还是同一台机器

  场景: 新建的沙箱会被机器启动
    假如 我已经登录了 token tok_abc
    并且 我创建了机群 team
    并且 我把机器接入机群 team
    当 我启动 "tnt fleet node --sandbox stub"
    并且 机群 team 里的节点状态应该是 ready
    并且 我执行 "tnt box create web"
    那么 退出码应该是 0
    并且 输出应该包含 state=running
    并且 沙箱 web 的状态应该是 running
    当 我停止它

  场景: 新建的沙箱会记下它起来了
    假如 我已经登录了 token tok_abc
    并且 我创建了机群 team
    并且 我把机器接入机群 team
    当 我启动 "tnt fleet node --sandbox stub"
    并且 机群 team 里的节点状态应该是 ready
    并且 我执行 "tnt box create web"
    并且 我执行 "tnt box events web"
    那么 退出码应该是 0
    并且 输出应该包含 created
    并且 输出应该包含 running
    当 我停止它

  场景: 离开机群之后可以再接入
    假如 我已经登录了 token tok_abc
    并且 我创建了机群 team
    并且 我把机器接入机群 team
    当 我执行 "tnt fleet disconnect"
    那么 退出码应该是 0
    当 我清空输出
    并且 我执行 "tnt fleet connect --fleet team"
    那么 退出码应该是 0
    并且 输出应该包含 Connected to fleet team as node
