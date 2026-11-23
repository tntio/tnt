# language: zh-CN
#
# 每个箱子一个自己的网络。
#
# 一台机器上跑着很多箱子。隔离只做在 API 那一层是不够的：箱子之间要是能互相
# 够着，一个 project 的箱子就能用另一个 project 的箱子的服务；反向转发的出口
# 也会被别的箱子顺手牵着走 —— 它连得上，那条通道就是它的了。
#
# 所以机器给每个箱子单独建一个网络。箱子有自己的地址，够到机器的地址是它
# 自己的那个网络的网关，不是所有箱子共用的那个。别的箱子不在同一个网络里，
# 连路由都没有：它连不上，也伪造不了别人的地址（不在同一个二层里）。
#
# 反向转发的端口就落在那个网关上：机器在箱子自己的网络里听，别的箱子的
# 网络里没有这个地址。
#
# 箱子睡了或者删了，网络也跟着没：机器不留东西。
功能: 网络
  作为机群里的机器
  我要给每个箱子一个自己的网络
  以便一个箱子够不着另一个箱子

  场景: 每个箱子有自己的网络
    假如 我有一个 project
    并且 我有权限使用机群 pool
    并且 我把机器接入机群 pool
    并且 我启动真网关
    并且 网关已经报出自己的地址
    并且 我启动 "tnt fleet node --sandbox stub"
    并且 节点已经连上平台
    当 我清空输出
    并且 我执行 "tnt box create one"
    那么 退出码应该是 0
    并且 我执行 "tnt box create two"
    那么 退出码应该是 0
    那么 两个箱子的网络不一样
    并且 机器给每个箱子一个网络

  场景: 箱子够到机器的地址是自己的网关
    假如 我有一个 project
    并且 我有权限使用机群 pool
    并且 我把机器接入机群 pool
    并且 我启动真网关
    并且 网关已经报出自己的地址
    并且 我启动 "tnt fleet node --sandbox stub"
    并且 节点已经连上平台
    当 我清空输出
    并且 我执行 "tnt box create one"
    那么 退出码应该是 0
    当 我启动 "tnt box ssh one --remote-forward 18096:127.0.0.1:18097"
    并且 错误输出最终应该包含 "the remote forward is ready"
    那么 箱子 one 的转发在自己的网关上
    当 我停止它

  场景: 别的箱子的转发在别的箱子的网络上
    假如 我有一个 project
    并且 我有权限使用机群 pool
    并且 我把机器接入机群 pool
    并且 我启动真网关
    并且 网关已经报出自己的地址
    并且 我启动 "tnt fleet node --sandbox stub"
    并且 节点已经连上平台
    当 我清空输出
    并且 我执行 "tnt box create one"
    那么 退出码应该是 0
    并且 我执行 "tnt box create two"
    那么 退出码应该是 0
    当 我启动 "tnt box ssh one --remote-forward 18096:127.0.0.1:18097"
    并且 错误输出最终应该包含 "the remote forward is ready"
    那么 箱子 one 的转发在自己的网关上
    当 我停止它
    当 我清空输出
    当 我启动 "tnt box ssh two --remote-forward 18098:127.0.0.1:18097"
    并且 错误输出最终应该包含 "the remote forward is ready"
    那么 箱子 two 的转发在自己的网关上
    当 我停止它

  场景: 箱子删了网络也跟着没
    假如 我有一个 project
    并且 我有权限使用机群 pool
    并且 我把机器接入机群 pool
    并且 我启动真网关
    并且 网关已经报出自己的地址
    并且 我启动 "tnt fleet node --sandbox stub"
    并且 节点已经连上平台
    当 我清空输出
    并且 我执行 "tnt box create one"
    那么 退出码应该是 0
    并且 我记下沙箱 one 的 id
    当 我执行 "tnt box delete one"
    那么 退出码应该是 0
    并且 机器把箱子 one 的网络拿走了
    当 我停止它

  场景: 箱子睡了网络也跟着没
    假如 我有一个 project
    并且 我有权限使用机群 pool
    并且 我把机器接入机群 pool
    并且 我启动真网关
    并且 网关已经报出自己的地址
    并且 我启动 "tnt fleet node --sandbox stub"
    并且 节点已经连上平台
    当 我清空输出
    并且 我执行 "tnt box create one"
    那么 退出码应该是 0
    并且 我记下沙箱 one 的 id
    当 我执行 "tnt box stop one"
    那么 退出码应该是 0
    并且 机器把箱子 one 的网络拿走了
    当 我停止它
