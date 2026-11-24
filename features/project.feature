# language: zh-CN
功能: 项目
  作为 tnt 的使用者
  我要用 project 标识我的身份
  以便后续命令知道我在操作哪个项目

  # 身份是一对密钥：私钥在本地，平台只存公钥。
  # 每个请求都由私钥签名，平台验签 —— 私钥不上线。

  场景: 建一个 project
    当 我执行 "tnt project create web"
    那么 退出码应该是 0
    并且 输出应该包含 Project web created
    并且 输出应该包含 prj_
    并且 本地保存的 project id 应该以 prj_ 开头

  场景: 第一个 project 成为当前 project
    当 我执行 "tnt project create web"
    并且 我执行 "tnt project current"
    那么 退出码应该是 0
    并且 输出应该包含 Project web
    并且 输出应该包含 prj_

  场景: 再建一个 project 不改当前 project
    假如 我有一个 project
    当 我执行 "tnt project create other"
    那么 退出码应该是 0
    并且 当前 project 应该是 main

  场景: 同一个名字不能建两次
    假如 我有一个 project
    当 我执行 "tnt project create main"
    那么 退出码应该是 2
    并且 错误输出应该包含 a project named main already exists

  场景: 列出本地的 project
    假如 我有一个 project
    并且 我有另一个 project
    当 我执行 "tnt project list"
    那么 退出码应该是 0
    并且 输出应该包含 main
    并且 输出应该包含 other
    并且 输出应该包含 prj_

  # 平台地址是用户给的：平台把 API 挂在哪个路径下是产品自己的事，用户不该
  # 被要求知道 /api/v1 这一截。配置里记裸地址，请求的时候再由 CLI 补上前缀。
  场景: 项目记住的是平台的裸地址
    当 我执行 "tnt project create web --endpoint <平台地址>"
    那么 退出码应该是 0
    并且 记住的平台地址应该是平台的地址

  场景: 输出里没有 API 前缀
    当 我执行 "tnt project create web --endpoint <平台地址>"
    那么 退出码应该是 0
    当 我执行 "tnt project current"
    那么 退出码应该是 0
    并且 输出应该包含平台的地址
    并且 输出不应该包含 /api/v1

  场景: 切换当前 project
    假如 我有一个 project
    并且 我有另一个 project
    当 我执行 "tnt project use other"
    那么 退出码应该是 0
    并且 输出应该包含 Now using project other
    并且 当前 project 应该是 other

  场景: project 可以用 id 指名
    假如 我有一个 project
    并且 我有另一个 project
    并且 我记下 project other 的 id
    当 我执行 "tnt project use 记下的 project id"
    那么 退出码应该是 0
    并且 输出应该包含 Now using project other
    并且 当前 project 应该是 other

  场景: 切换到不存在的 project
    假如 我有一个 project
    当 我执行 "tnt project use nope"
    那么 退出码应该是 2
    并且 错误输出应该包含 no project matches

  场景: 忘掉一个 project 只动本地
    假如 我有一个 project
    并且 我有另一个 project
    当 我执行 "tnt project forget other"
    那么 退出码应该是 0
    并且 输出应该包含 Forgot project other
    并且 本地没有 project other
    并且 本地还有 project main

  场景: 忘掉不存在的 project
    假如 我有一个 project
    当 我执行 "tnt project forget nope"
    那么 退出码应该是 2
    并且 错误输出应该包含 no project matches

  场景: rotate 换掉密钥，id 不变
    假如 我有一个 project
    并且 我记下当前 project id
    当 我执行 "tnt project rotate main"
    那么 退出码应该是 0
    并且 输出应该包含 Project main rotated
    并且 本地保存的 project id 应该还是记下的那个

  场景: rotate 之后旧私钥不作数
    假如 我有一个 project
    并且 我记下当前 project 的私钥
    当 我执行 "tnt project rotate main"
    并且 环境变量 TNT_PROJECT_KEY 是记下的私钥
    当 我执行 "tnt box list"
    那么 退出码应该是 1
    并且 错误输出应该包含 401

  场景: 删除远端的 project
    假如 我有一个 project
    当 我执行 "tnt project delete main"
    那么 退出码应该是 0
    并且 输出应该包含 Project main deleted

  场景: 还有箱子的 project 不能删
    假如 我有一个 project
    并且 我创建了机群 pool
    并且 我给机群 pool 加一台机器
    并且 我已经创建了沙箱 web
    当 我执行 "tnt project delete main"
    那么 退出码应该是 1
    并且 错误输出应该包含 still holds

  场景: 第一次用就自动建一个默认 project
    当 我执行 "tnt box list"
    那么 退出码应该是 0
    并且 本地保存的 project id 应该以 prj_ 开头
    并且 当前 project 应该是 default

  场景: --project 选另一个 project
    假如 我有一个 project
    并且 我有另一个 project
    并且 我创建了机群 pool
    并且 我给机群 pool 加一台机器
    并且 平台把 project other 加进机群 pool
    当 我执行 "tnt box create web --project other"
    那么 退出码应该是 0
    并且 输出应该包含 Box web created
    当 我执行 "tnt box list --project other"
    那么 退出码应该是 0
    并且 输出应该包含 web
    当 我清空输出
    并且 我执行 "tnt box list"
    那么 退出码应该是 0
    并且 输出不应该包含 web

  场景: TNT_PROJECT 环境变量选 project
    假如 我有一个 project
    并且 我有另一个 project
    并且 我创建了机群 pool
    并且 我给机群 pool 加一台机器
    并且 平台把 project other 加进机群 pool
    当 我执行 "tnt box create web --project other"
    并且 环境变量 TNT_PROJECT 是 other
    当 我执行 "tnt box list"
    那么 退出码应该是 0
    并且 输出应该包含 web

  场景: 脚本用环境变量里的密钥，不碰本地文件
    假如 我有一个 project
    并且 我记下当前 project 的私钥
    并且 我记下当前 project id
    并且 环境变量 TNT_PROJECT_KEY 是记下的私钥
    并且 环境变量 TNT_PROJECT_ID 是记下的 id
    当 我执行 "tnt project forget main"
    当 我执行 "tnt box list"
    那么 退出码应该是 0

  场景: 密钥不对时平台拒绝
    假如 我有一个 project
    并且 环境变量 TNT_PROJECT_KEY 是 enp6enp6enp6enp6enp6enp6enp6enp6enp6enp6eno
    当 我执行 "tnt box list"
    那么 退出码应该是 1
    并且 错误输出应该包含 401

  场景: 两个 project 是两个身份
    假如 我有一个 project
    并且 我有另一个 project
    那么 两个 project 是两个身份
