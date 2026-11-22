# language: zh-CN
功能: 机群
  作为 tnt 的使用者
  我要能把沙箱放进机群里
  以便和同一组人共享一块地方

  场景: 创建机群
    假如 我有一个 project
    当 我执行 "tnt fleet create pool"
    那么 退出码应该是 0
    并且 输出应该包含 Fleet pool created
    并且 输出应该包含 id=flt_

  场景: 机群可以定箱子闲多久就睡
    假如 我有一个 project
    当 我执行 "tnt fleet create pool --idle-minutes 5"
    那么 退出码应该是 0
    并且 输出应该包含 Fleet pool created
    并且 输出应该包含 boxes sleep after 5 idle minutes

  场景: 机群可以定箱子多大
    假如 我有一个 project
    当 我执行 "tnt fleet create pool --cpus 2 --memory-mib 1024"
    那么 退出码应该是 0
    并且 输出应该包含 each box gets 2 CPUs and 1024 MiB

  场景: 机群的设置只属于建机群
    假如 我有一个 project
    并且 我创建了机群 pool
    当 我执行 "tnt box create web --idle-minutes 5"
    那么 退出码应该是 2
    并且 错误输出应该包含 belong to `tnt fleet create`

  场景: 同名机群不能重复创建
    假如 我有一个 project
    并且 我创建了机群 pool
    当 我执行 "tnt fleet create pool"
    那么 退出码应该是 1
    并且 错误输出应该包含 already exists

  场景: 机群名字必须是合法的域名标签
    假如 我有一个 project
    当 我执行 "tnt fleet create My_Team"
    那么 退出码应该是 2
    并且 错误输出应该包含 lowercase letters

  场景: 列出管理的机群
    假如 我有一个 project
    并且 我创建了机群 pool
    当 我执行 "tnt fleet list"
    那么 退出码应该是 0
    并且 输出应该包含 NAME
    并且 输出应该包含 ACCESS
    并且 输出应该包含 pool
    并且 输出应该包含 none

  场景: 上了名单就是成员
    假如 我有一个 project
    并且 我创建了机群 pool
    并且 我执行 "tnt fleet join pool"
    当 我执行 "tnt fleet list"
    那么 退出码应该是 0
    并且 输出应该包含 member

  场景: 没有机群时列出空列表
    假如 我有一个 project
    当 我执行 "tnt fleet list"
    那么 退出码应该是 0
    并且 输出应该包含 No fleets found

  场景: 删除自己创建的机群
    假如 我有一个 project
    并且 我创建了机群 pool
    当 我把机器移出机群 pool
    并且 我执行 "tnt fleet delete pool"
    那么 退出码应该是 0
    并且 输出应该包含 Fleet pool deleted

  场景: 机群可以用 id 指名
    假如 我有一个 project
    并且 我创建了机群 pool
    并且 我记下机群 pool 的 id
    当 我把机器移出机群 pool
    并且 我执行 "tnt fleet delete 记下的机群 id"
    那么 退出码应该是 0
    并且 输出应该包含 Fleet pool deleted

  场景: 指名不存在的机群会报错
    假如 我有一个 project
    当 我执行 "tnt fleet delete ghost"
    那么 退出码应该是 1
    并且 错误输出应该包含 no fleet matches

  场景: 机群里还有机器时不能删除
    假如 我有一个 project
    并且 我创建了机群 pool
    当 我执行 "tnt fleet delete pool"
    那么 退出码应该是 1
    并且 错误输出应该包含 still has

  场景: 机群里还有沙箱时不能删除
    假如 我有一个 project
    并且 我创建了机群 pool
    并且 我已经创建了沙箱 web
    当 我把机器移出机群 pool
    并且 我执行 "tnt fleet delete pool"
    那么 退出码应该是 1
    并且 错误输出应该包含 still holds

  场景: 任何系统 project 都能删除机群
    假如 我有一个 project
    并且 我创建了机群 pool
    当 我把机器移出机群 pool
    并且 平台把 project other 标记成系统 project
    当 我用另一个 project 执行 "tnt fleet delete pool"
    那么 退出码应该是 0
    并且 输出应该包含 Fleet pool deleted

  场景: 普通用户不能建机群
    假如 我有一个 project
    并且 我创建了机群 pool
    当 我用另一个 project 执行 "tnt fleet create theirs"
    那么 退出码应该是 2
    并且 错误输出应该包含 unknown command "fleet"

  场景: 普通用户眼里根本没有 fleet 这个命令
    假如 我有一个 project
    当 我用另一个 project 执行 "tnt fleet"
    那么 退出码应该是 2
    并且 错误输出应该包含 unknown command "fleet"
    并且 错误输出不应该包含 expected a subcommand
    并且 错误输出不应该包含 fleet create

  场景: 普通用户看不到机群命令
    假如 我有一个 project
    当 我用另一个 project 执行 "tnt help"
    那么 退出码应该是 0
    并且 输出不应该包含 tnt fleet

  场景: 系统 project 看得到机群命令
    假如 我有一个 project
    当 我执行 "tnt help"
    那么 退出码应该是 0
    并且 输出应该包含 tnt fleet
    当 我执行 "tnt fleet --help"
    那么 退出码应该是 0
    并且 输出应该包含 tnt fleet create
    并且 输出应该包含 tnt fleet list

  场景: 建机群不给使用权
    假如 我有一个 project
    并且 我创建了机群 pool
    当 我执行 "tnt box create web"
    那么 退出码应该是 1
    并且 错误输出应该包含 no_permission

  场景: 加入自己的机群
    假如 我有一个 project
    并且 我创建了机群 pool
    当 我执行 "tnt fleet join pool"
    那么 退出码应该是 0
    并且 输出应该包含 Joined fleet pool

  场景: 另一个系统 project 也能加入
    假如 我有一个 project
    并且 我创建了机群 pool
    并且 平台把 project other 标记成系统 project
    当 我用另一个 project 执行 "tnt fleet join pool"
    那么 退出码应该是 0
    并且 输出应该包含 Joined fleet pool

  场景: 公开的机群也能加入
    假如 我有一个 project
    并且 我创建了机群 pool
    并且 平台把机群 pool 设置成公开
    并且 平台把 project other 标记成系统 project
    当 我用另一个 project 执行 "tnt fleet join pool"
    那么 退出码应该是 0
    并且 输出应该包含 Joined fleet pool

  场景: 公开的机群只给使用权
    假如 我有一个 project
    并且 我创建了机群 pool
    并且 平台把机群 pool 设置成公开
    并且 平台把 project other 标记成系统 project
    当 我用另一个 project 执行 "tnt fleet list"
    那么 退出码应该是 0
    并且 输出应该包含 public
    并且 输出不应该包含 member

  场景: 平台把机群开放给指定用户使用
    假如 我有一个 project
    并且 我创建了机群 pool
    并且 平台把 project other 加进机群 pool
    当 我用另一个 project 执行 "tnt box create web"
    那么 退出码应该是 0
    并且 输出应该包含 Box web created
    并且 输出不应该包含 fleet=

  场景: 成员只有使用权，没有系统身份
    假如 我有一个 project
    并且 我创建了机群 pool
    并且 平台把 project other 加进机群 pool
    当 我用另一个 project 执行 "tnt box create web"
    那么 退出码应该是 0
    并且 输出应该包含 Box web created
    当 我清空输出
    并且 我用另一个 project 执行 "tnt fleet delete pool"
    那么 退出码应该是 2
    并且 错误输出应该包含 unknown command "fleet"

  场景: 成员不能删别的 project 的沙箱
    假如 我有一个 project
    并且 我创建了机群 pool
    并且 我已经创建了沙箱 web
    并且 平台把 project other 加进机群 pool
    当 我用另一个 project 执行 "tnt box delete web"
    那么 退出码应该是 1
    并且 错误输出应该包含 no box matches

  场景: 机群列表可以输出 JSON
    假如 我有一个 project
    并且 我创建了机群 pool
    当 我执行 "tnt fleet list --json"
    那么 退出码应该是 0
    并且 输出应该包含 "name": "pool"
    并且 输出应该包含 "access": "none"
