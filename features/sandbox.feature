# language: zh-CN
功能: 沙箱
  作为机群里的机器
  我要用容器跑箱子
  以便箱子是一个真的机器，而不是一个假的

  场景: 没有 init 的 rootfs 不能开机群节点
    假如 我有一个 project
    并且 我准备好了没有 init 的 rootfs
    当 我执行 "tnt fleet node --sandbox podman --fleet-dir <dir>/fleet"
    那么 退出码应该是 1
    并且 错误输出应该包含 /sbin/init
    并且 错误输出应该包含 PID 1

  场景: 停箱子用箱子 init 认的关机信号
    假如 我有一个 project
    当 机器要停一个 init 是 systemd 的箱子
    那么 它用的信号是 SIGRTMIN+4
    当 机器要停一个 init 是 busybox 的箱子
    那么 它用的信号是 SIGTERM

  场景: 机群节点只在 Linux 上跑
    假如 我有一个 project
    并且 我准备好了有 init 的 rootfs
    当 机群节点只在 Linux 上跑
