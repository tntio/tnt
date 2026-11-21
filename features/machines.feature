# language: zh-CN
功能: 机群与机器
  作为 tnt 的使用者
  我要有一组机器可以跑沙箱
  以便沙箱有地方落脚

  场景: 机群里没有机器就建不了沙箱
    假如 我已经登录了 token tok_abc
    并且 我创建了空机群 team
    当 我执行 "tnt box create web"
    那么 退出码应该是 1
    并且 错误输出应该包含 no machine is serving fleet

  场景: 沙箱落在机群的机器上
    假如 我已经登录了 token tok_abc
    并且 我创建了机群 team
    当 我执行 "tnt box create web"
    那么 退出码应该是 0
    并且 输出应该包含 fleet=team
    并且 输出应该包含 node=

  场景: 沙箱列表里有机器这一列
    假如 我已经登录了 token tok_abc
    并且 我创建了机群 team
    并且 我已经创建了沙箱 web
    当 我执行 "tnt box list"
    那么 退出码应该是 0
    并且 输出应该包含 FLEET
    并且 输出应该包含 NODE

  场景: 普通用户的沙箱列表里没有机群也没有机器
    假如 我已经登录了 token tok_abc
    并且 我创建了机群 team
    并且 管理员把 token tok_other 加进机群 team
    并且 另一个账号创建了沙箱 theirs
    当 我用另一个 token 执行 "tnt box list"
    那么 退出码应该是 0
    并且 输出应该包含 theirs
    并且 输出不应该包含 FLEET
    并且 输出不应该包含 NODE

  场景: 机群列表里有机器数量
    假如 我已经登录了 token tok_abc
    并且 我创建了机群 team
    当 我执行 "tnt fleet list"
    那么 退出码应该是 0
    并且 输出应该包含 NODES
    并且 输出应该包含 team

  场景: 机器离开机群
    假如 我已经登录了 token tok_abc
    并且 我创建了机群 team
    并且 我把机器接入机群 team
    当 我执行 "tnt fleet disconnect"
    那么 退出码应该是 0
    并且 输出应该包含 Left fleet team

  场景: 没入网的机器不能离开机群
    假如 我已经登录了 token tok_abc
    当 我执行 "tnt fleet disconnect"
    那么 退出码应该是 1
    并且 错误输出应该包含 not connected to a fleet

  场景: 沙箱落在最闲的机器上
    假如 我已经登录了 token tok_abc
    并且 我创建了空机群 team
    并且 我给机群 team 加两台机器
    并且 我已经创建了沙箱 web
    当 我执行 "tnt box create api"
    那么 退出码应该是 0
    并且 两台机器上的沙箱数一样

  场景: 掉线的机器不再接活
    假如 我已经登录了 token tok_abc
    并且 我创建了空机群 team
    并且 我给机群 team 加两台机器
    并且 我把机群 team 里的机器 machine-a 标记为掉线
    当 我执行 "tnt box create web"
    那么 退出码应该是 0
    并且 沙箱没有落在掉线的机器上

  场景: 机群里的机器全部掉线就建不了沙箱
    假如 我已经登录了 token tok_abc
    并且 我创建了空机群 team
    并且 我给机群 team 加两台机器
    并且 我把机群 team 里的机器 machine-a 标记为掉线
    并且 我把机群 team 里的机器 machine-b 标记为掉线
    当 我执行 "tnt box create web"
    那么 退出码应该是 1
    并且 错误输出应该包含 no machine is serving fleet

  场景: 机器满了新箱子就等着
    假如 我已经登录了 token tok_abc
    并且 我创建了机群 team
    当 我执行 "tnt box create one"
    并且 我执行 "tnt box create two"
    并且 我执行 "tnt box create three"
    并且 我执行 "tnt box create four"
    那么 退出码应该是 0
    并且 输出应该包含 state=running
    当 我执行 "tnt box create five"
    那么 退出码应该是 0
    并且 输出应该包含 waiting_capacity

  场景: 超卖比让一台机器接更多箱子
    假如 我已经登录了 token tok_abc
    并且 我创建了超卖比是 2 的机群 team
    当 我执行 "tnt box create one"
    并且 我执行 "tnt box create two"
    并且 我执行 "tnt box create three"
    并且 我执行 "tnt box create four"
    并且 我执行 "tnt box create five"
    那么 退出码应该是 0
    并且 输出应该包含 state=running
