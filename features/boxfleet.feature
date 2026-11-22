# language: zh-CN
功能: 沙箱与机群
  作为 tnt 的使用者
  我要在机群里建沙箱
  以便沙箱有个明确的归属

  场景: 系统 project 没有机群时建不了沙箱
    假如 我有一个 project
    当 我执行 "tnt box create web"
    那么 退出码应该是 1
    并且 错误输出应该包含 no fleet is available

  场景: 普通用户没有机群时只被告知没权限
    假如 我有一个 project
    并且 我创建了机群 pool
    当 我用另一个 project 执行 "tnt box create web"
    那么 退出码应该是 1
    并且 错误输出应该包含 no_permission
    并且 错误输出应该包含 do not have permission
    并且 错误输出不应该包含 fleet

  场景: 客户端不能指定机群
    假如 我有一个 project
    并且 我创建了机群 one
    并且 我创建了机群 two
    当 我执行 "tnt box create web --fleet two"
    那么 退出码应该是 2
    并且 错误输出应该包含 --fleet

  场景: 普通用户也不能指定机群
    假如 我有一个 project
    并且 我创建了机群 pool
    当 我用另一个 project 执行 "tnt box create web --fleet pool"
    那么 退出码应该是 2
    并且 错误输出应该包含 --fleet

  场景: 只有一个机群时直接用它
    假如 我有一个 project
    并且 我有权限使用机群 pool
    当 我执行 "tnt box create web"
    那么 退出码应该是 0
    并且 输出应该包含 fleet=pool

  场景: 非 public 的机群优先于 public 的机群
    假如 我有一个 project
    并且 我有权限使用机群 mine
    并且 另一个 project 创建了机群 theirs
    并且 平台把机群 theirs 设置成公开
    并且 我给机群 theirs 加一台机器
    当 我执行 "tnt box create web"
    那么 退出码应该是 0
    并且 输出应该包含 fleet=mine

  场景: 多个非 public 的机群选最新创建的
    假如 我有一个 project
    并且 我有权限使用机群 one
    并且 我有权限使用机群 two
    当 我执行 "tnt box create web"
    那么 退出码应该是 0
    并且 输出应该包含 fleet=two

  场景: 只有 public 的机群时选最新创建的
    假如 我有一个 project
    并且 我创建了机群 one
    并且 我创建了机群 two
    并且 平台把机群 one 设置成公开
    并且 平台把机群 two 设置成公开
    当 我执行 "tnt box create web"
    那么 退出码应该是 0
    并且 输出应该包含 fleet=two

  场景: 选中的机群没有容量也不换别的机群
    假如 我有一个 project
    并且 我创建了机群 pool
    并且 我创建了空机群 empty
    并且 我有权限使用机群 pool
    并且 我有权限使用机群 empty
    当 我执行 "tnt box create web"
    那么 退出码应该是 0
    并且 输出应该包含 fleet=empty
    并且 输出应该包含 waiting_capacity
    并且 输出不应该包含 fleet=pool

  场景: 自己建的机群也得有用权才能放箱子
    假如 我有一个 project
    并且 我创建了机群 pool
    当 我执行 "tnt box create web"
    那么 退出码应该是 1
    并且 错误输出应该包含 no_permission
    并且 错误输出应该包含 member list

  场景: 别人建的机群也能放箱子
    假如 我有一个 project
    并且 另一个 project 创建了机群 pool
    并且 我有权限使用机群 pool
    当 我执行 "tnt box create web"
    那么 退出码应该是 0
    并且 输出应该包含 Box web created

  场景: 普通用户不选机群，平台替他挑一个能放箱子的
    假如 我有一个 project
    并且 我创建了机群 pool
    并且 平台把 project other 加进机群 pool
    当 我用另一个 project 执行 "tnt box create web"
    那么 退出码应该是 0
    并且 输出应该包含 Box web created
    并且 输出不应该包含 fleet=

  场景: 同一个 project 可以有同名沙箱
    假如 我有一个 project
    并且 我已经创建了沙箱 web
    当 我执行 "tnt box create web"
    那么 退出码应该是 0
    并且 输出应该包含 Box web created
    并且 输出应该包含 id=box_

  场景: 沙箱列表里有机群这一列
    假如 我有一个 project
    并且 我创建了机群 pool
    并且 我已经创建了沙箱 web
    当 我执行 "tnt box list"
    那么 退出码应该是 0
    并且 输出应该包含 FLEET
    并且 输出应该包含 pool

  场景: 普通用户的沙箱列表里没有机群
    假如 我有一个 project
    并且 我创建了机群 pool
    并且 平台把 project other 加进机群 pool
    并且 另一个 project 创建了沙箱 theirs
    当 我用另一个 project 执行 "tnt box list"
    那么 退出码应该是 0
    并且 输出应该包含 theirs
    并且 输出不应该包含 FLEET

  场景: 删除沙箱
    假如 我有一个 project
    并且 我已经创建了沙箱 web
    当 我执行 "tnt box delete web"
    那么 退出码应该是 0
    并且 输出应该包含 Box web deleted
    当 我清空输出
    并且 我执行 "tnt box list"
    那么 输出不应该包含 web

  场景: 删除不存在的沙箱
    假如 我有一个 project
    当 我执行 "tnt box delete ghost"
    那么 退出码应该是 1
    并且 错误输出应该包含 no box matches

  场景: 名字指向好几个沙箱时报错
    假如 我有一个 project
    并且 我已经创建了沙箱 web
    并且 我已经创建了沙箱 web
    并且 我记下沙箱 web 的 id
    当 我执行 "tnt box delete web"
    那么 退出码应该是 1
    并且 错误输出应该包含 names 2 boxes
    并且 错误输出应该包含 use the id
    当 我清空输出
    并且 我执行 "tnt box delete 记下的沙箱 id"
    那么 退出码应该是 0
    并且 输出应该包含 Box web deleted

  场景: 只有入网命令接受 --fleet
    假如 我有一个 project
    当 我执行 "tnt box list --fleet pool"
    那么 退出码应该是 2
    并且 错误输出应该包含 --fleet belongs to

  场景: 箱子删了机器就把箱子收走
    假如 我有一个 project
    并且 我有权限使用机群 pool
    并且 我把机器接入机群 pool
    并且 我启动 "tnt fleet node --sandbox stub"
    并且 节点已经连上平台
    当 我执行 "tnt box create web"
    并且 我执行 "tnt box delete web"
    那么 退出码应该是 0
    并且 错误输出最终应该包含 "removed the box"
