# language: zh-CN
#
# 块：一块逻辑磁盘。
#
# 和沙箱一样，块是 project 的东西：有自己的 id（blk_…）和名字。名字只是
# 标签，可以重名；id 才唯一。别的 project 看不到它的私有块，也指不了它。
#
# 公开块：和机群一样，系统 project 得对自己的块执行 tnt block public 才是
# 公开块，也只有系统 project 能把自己的块公开。别的 project 都能在
# tnt block list 里看到公开块、都能 fork；除此之外对它们什么也不能做——
# 不能绑定给沙箱，不能挂到本机，也不能删。系统 project 对自己的块（公开
# 与否）有全部的权利：能挂载、能绑定、能删。
#
# 块只有两种状态：
#
#   detached   现在没人用它
#   attached   有人正挂着它：一个在跑的沙箱拿它当根目录，或者一台 Linux
#              机器把它挂在本机
#
# 绑定和挂载是两件事：
#
#   绑定     沙箱创建时指定根块（--block），或者用 --from 指定要 fork 的源块
#            （--from 默认是 rootfs，所以都不指定时就是 fork 系统 project 的
#            公开块 rootfs）。fork 出来的块名字和沙箱一样，绑定给沙箱。
#            一个块不能绑定给两个沙箱；
#            沙箱在跑或者在睡都算绑定着。绑定给沙箱的块不能删，删掉沙箱
#            才解除绑定。
#
#   挂载     沙箱启动（包括创建后立刻启动）时才去认领块、把它挂成根目录。
#            如果这时候块是 attached——挂在本机，或者被别的写者拿着——沙箱
#            启动不了。沙箱一睡，写者租约释放，块回到 detached，可以挂到
#            本机，醒来（可以落到另一台机器）再认领。
#
# 一块盘只有一个写者：同一个块不能同时挂两次，也不能一边挂着一边删。绑定
# 时不要求块是空闲的：挂在本机的块也可以绑定给沙箱，只是本地取消挂载之前
# 沙箱启动不了。
#
# 元数据走平台，数据直连对象存储。平台把块的元数据记在自己的数据库里
# （以后要换 TiDB 只换这一层），并持有对象存储（S3 / MinIO）的地址和凭据；
# 客户端和节点都不碰数据库、也不拿长期凭据：平台按请求签发短时的对象 URL，
# 它们拿 URL 直接读写对象存储。
#
# 谁挂盘谁当写者：沙箱根目录的写者在机群的节点上，本机挂载的写者在客户端
# 自己的进程里——同一份写者代码，跑在有盘的那台机器上。
#
# 块里的文件系统有 ext4 和 xfs（--fs 选，默认 ext4）。新建的块是空的，第一
# 次被使用时写者把它格式化成那个文件系统；fork 出来的块从父块当前已发布的
# 版本起步，继承父块的文件系统和大小，不拷数据。没有单独的 rootfs 模板：
# 块里的文件系统就是沙箱的根目录，根的内容来自 rootfs 公开块（或者别的块）。
#
# resize 把空闲（detached）的块调大；挂着的块、运行中沙箱的根块不能调。
# 只支持变大，不支持缩小。只改虚拟大小：已发布版本的 manifest 和数据 pack 都
# 不动（新增的空间读作零），块里的文件系统在下次可写挂载或者沙箱下次启动时
# 扩展到新的大小，并由那次挂载发布带新大小的 manifest；在那之前不增长的写者
# （只读挂载、import、compact）拒绝发布。
#
# 写进去的东西什么时候算数：
#
#   后台检查点定期发布（每 10 秒看一次写层：攒到 64 MiB，或者一分钟没
#   发布过且脏了，就发一版）；umount、沙箱停机把最后一次发布做完才算成功。
#   发布成功之前掉电或掉机器，块停在上一次检查点，不会坏。
#
# 本机挂载（Linux，root）：tnt 客户端自己当写者——向平台认领写者租约，拿
# 版本和签名 URL，自己读写对象存储——把内核的 NBD 设备接到块上，再把块的
# 文件系统（ext4 或 xfs）挂进目录树。mount 命令起一个后台 daemon（跟
# juicefs mount 一样），等挂载完成后返回；umount 让 daemon 卸载 + 最后一次
# 发布 + 释放。
#
# umount --force 先走这条正常路径：正常时它和普通 umount 一模一样，不多
# 说一句。只有 daemon 不在、卡住、或者挂载点还挂着的时候，它才自己把 daemon
# 该做的事做一遍——停掉 daemon、卸载挂载点、断开 NBD 设备、删掉挂载留下的
# 文件（socket、状态文件、写层临时文件），再让平台放开这个块。没发布的写入
# 可能丢。普通 umount 不动的东西它也不动：挂载时建的目录、daemon 的日志、
# 共享的块缓存、不是这个挂载的挂载和设备、不是这个挂载的写者租约。什么都
# 不剩的时候它什么也不做。
#
# 导出和导入（不要求 Linux 或 root）：
#
#   export   把块当前已发布的版本写成一个 raw 稀疏镜像，文件大小严格等于块
#            的虚拟大小，空洞就是全零；它只拿读者 pin，不抢写者租约，也不
#            改动块。没有已发布文件系统的块不能导出；目标文件已存在时必须
#            加 --force 才覆盖，导出失败不会留下半截目标文件。
#
#   import   只接受 export 产出的 raw 镜像：必须是普通文件、大小等于目标块
#            的虚拟大小、内容带目标块文件系统的魔数（ext4 的 0xef53 或 xfs
#            的 XFSB），tar 和其他文件都会被拒绝。新创建的空块可以直接导入；
#            已有已发布文件系统的块必须加 --force，且 --force 是整盘替换，
#            镜像里是零（空洞）的地方不会回落到旧内容，旧文件不会残留。导入
#            直接走 writer 的写层和发布流程，不挂载文件系统；失败不会发布
#            新版本。块被别的写者挂着（attached）时导入会被拒绝。
功能: 块
  作为 tnt 的使用者
  我要创建、fork 和管理块，把它挂成沙箱的根目录，也能把它挂到自己的 Linux 电脑上
  以便沙箱和本机共用同一块磁盘

  # ------------------------------------------------------- 创建和列表

  场景: 创建一个块
    假如 我有一个 project
    当 我执行 "tnt block create data"
    那么 退出码应该是 0
    并且 输出应该包含 Block data created
    并且 输出应该包含 id=blk_
    并且 输出应该包含 size=10G
    并且 输出应该包含 fs=ext4

  场景: 块的大小可以指定
    假如 我有一个 project
    当 我执行 "tnt block create data --size 20G"
    那么 退出码应该是 0
    并且 输出应该包含 size=20G
    当 我清空输出
    并且 我执行 "tnt block show data"
    那么 退出码应该是 0
    并且 输出应该包含 Size: 20G

  场景: 块的大小写法不对会被拒绝
    假如 我有一个 project
    当 我执行 "tnt block create data --size huge"
    那么 退出码应该是 2
    并且 错误输出应该包含 invalid size

  场景: 调整空闲块的大小
    假如 我有一个 project
    并且 我执行 "tnt block create data --size 10G"
    当 我清空输出
    并且 我执行 "tnt block resize data --size 20G"
    那么 退出码应该是 0
    并且 输出应该包含 Block data resized
    并且 输出应该包含 size=20G
    当 我清空输出
    并且 我执行 "tnt block show data"
    那么 退出码应该是 0
    并且 输出应该包含 Size: 20G

  场景: 调整块大小的写法不对会被拒绝
    假如 我有一个 project
    并且 我执行 "tnt block create data --size 10G"
    当 我清空输出
    并且 我执行 "tnt block resize data --size huge"
    那么 退出码应该是 2
    并且 错误输出应该包含 invalid size

  场景: resize 需要指明新的大小
    假如 我有一个 project
    并且 我执行 "tnt block create data --size 10G"
    当 我清空输出
    并且 我执行 "tnt block resize data"
    那么 退出码应该是 2
    并且 错误输出应该包含 --size is required

  场景: 块不能缩小
    假如 我有一个 project
    并且 我执行 "tnt block create data --size 20G"
    当 我清空输出
    并且 我执行 "tnt block resize data --size 10G"
    那么 退出码应该是 1
    并且 错误输出应该包含 cannot shrink

  场景: fork 继承调整后的大小
    假如 我有一个 project
    并且 我执行 "tnt block create base --size 10G"
    并且 我执行 "tnt block resize base --size 20G"
    当 我清空输出
    并且 我执行 "tnt block fork child --from base"
    那么 退出码应该是 0
    当 我清空输出
    并且 我执行 "tnt block show child"
    那么 退出码应该是 0
    并且 输出应该包含 Size: 20G

  场景: 调整后的块可以输出 JSON
    假如 我有一个 project
    并且 我执行 "tnt block create data --size 10G"
    当 我清空输出
    并且 我执行 "tnt block resize data --size 20G --json"
    那么 退出码应该是 0
    并且 输出应该包含 "size": "20G"

  场景: 块的文件系统可以指定
    假如 我有一个 project
    当 我执行 "tnt block create data --fs xfs"
    那么 退出码应该是 0
    并且 输出应该包含 fs=xfs
    当 我清空输出
    并且 我执行 "tnt block show data"
    那么 退出码应该是 0
    并且 输出应该包含 FS: xfs

  场景: 不认识的文件系统会被拒绝
    假如 我有一个 project
    当 我执行 "tnt block create data --fs btrfs"
    那么 退出码应该是 2
    并且 错误输出应该包含 unsupported filesystem

  场景: 新建的块没有父块
    假如 我有一个 project
    并且 我执行 "tnt block create data"
    当 我清空输出
    并且 我执行 "tnt block show data"
    那么 退出码应该是 0
    并且 输出应该包含 FS: ext4
    并且 输出不应该包含 Parent:

  场景: 没有块时列出空列表
    假如 我有一个 project
    当 我执行 "tnt block list"
    那么 退出码应该是 0
    并且 输出应该包含 No blocks found

  场景: 列出已有的块
    假如 我有一个 project
    并且 我执行 "tnt block create data"
    当 我清空输出
    并且 我执行 "tnt block list"
    那么 退出码应该是 0
    并且 输出应该包含 NAME
    并且 输出应该包含 SIZE
    并且 输出应该包含 FS
    并且 输出应该包含 STATE
    并且 输出应该包含 data
    并且 输出应该包含 detached

  场景: 列表里有公开块
    假如 我有一个 project
    并且 我执行 "tnt block create mine"
    并且 系统 project 发布了公开块 ubuntu
    当 我清空输出
    并且 我执行 "tnt block list"
    那么 退出码应该是 0
    并且 输出应该包含 mine
    并且 输出应该包含 ubuntu
    并且 输出应该包含 public

  场景: 块列表可以输出 JSON
    假如 我有一个 project
    并且 我执行 "tnt block create data"
    当 我清空输出
    并且 我执行 "tnt block list --json"
    那么 退出码应该是 0
    并且 输出应该包含 "name": "data"
    并且 输出应该包含 "state": "detached"

  场景: 块可以用 id 指名
    假如 我有一个 project
    并且 我执行 "tnt block create data"
    并且 我记下块 data 的 id
    当 我清空输出
    并且 我执行 "tnt block show 记下的块 id"
    那么 退出码应该是 0
    并且 输出应该包含 Name: data

  场景: 指名不存在的块会报错
    假如 我有一个 project
    当 我执行 "tnt block delete ghost"
    那么 退出码应该是 1
    并且 错误输出应该包含 no block matches

  场景: 同名的块要靠 id 区分
    假如 我有一个 project
    并且 我执行 "tnt block create data"
    并且 我执行 "tnt block create data"
    当 我清空输出
    并且 我执行 "tnt block show data"
    那么 退出码应该是 1
    并且 错误输出应该包含 names 2 blocks

  场景: 只列出自己的块和公开块
    假如 我有一个 project
    并且 我执行 "tnt block create mine"
    并且 我有另一个 project
    并且 我用另一个 project 执行 "tnt block create theirs"
    并且 系统 project 发布了公开块 ubuntu
    当 我清空输出
    并且 我执行 "tnt block list"
    那么 退出码应该是 0
    并且 输出应该包含 mine
    并且 输出应该包含 ubuntu
    并且 输出不应该包含 theirs

  场景: 删除一个块
    假如 我有一个 project
    并且 我执行 "tnt block create data"
    当 我清空输出
    并且 我执行 "tnt block delete data"
    那么 退出码应该是 0
    并且 输出应该包含 Block data deleted
    当 我清空输出
    并且 我执行 "tnt block show data"
    那么 退出码应该是 1
    并且 错误输出应该包含 no block matches

  场景: 块的列表不接受参数
    假如 我有一个 project
    当 我执行 "tnt block list data"
    那么 退出码应该是 2
    并且 错误输出应该包含 expected no arguments

  场景: 创建块需要一个名字
    假如 我有一个 project
    当 我执行 "tnt block create"
    那么 退出码应该是 2
    并且 错误输出应该包含 expected exactly one block name

  # ------------------------------------------------------- fork 和公开块

  # fork：从父块当前已发布的版本起步，子块是独立的新块，parent 是父块的
  # id。fork 出来的块继承父块的文件系统和大小，不拷数据。
  场景: 从公开块 fork 自己的块
    假如 我有一个 project
    并且 系统 project 发布了公开块 ubuntu
    当 我清空输出
    并且 我执行 "tnt block fork webroot --from ubuntu"
    那么 退出码应该是 0
    并且 输出应该包含 Block webroot forked
    并且 输出应该包含 parent=blk_
    当 我清空输出
    并且 我执行 "tnt block show webroot"
    那么 退出码应该是 0
    并且 输出应该包含 State: detached
    并且 输出应该包含 Parent: blk_

  场景: 从自己的块 fork
    假如 我有一个 project
    并且 我执行 "tnt block create base --fs xfs"
    当 我清空输出
    并且 我执行 "tnt block fork child --from base"
    那么 退出码应该是 0
    并且 输出应该包含 Block child forked
    当 我清空输出
    并且 我执行 "tnt block show child"
    那么 退出码应该是 0
    并且 输出应该包含 FS: xfs
    并且 输出应该包含 Parent: blk_

  场景: fork 不存在的块会报错
    假如 我有一个 project
    当 我执行 "tnt block fork child --from ghost"
    那么 退出码应该是 1
    并且 错误输出应该包含 no block matches

  场景: 别的 project 的私有块不能 fork
    假如 我有一个 project
    并且 我有另一个 project
    并且 我用另一个 project 执行 "tnt block create theirs"
    当 我清空输出
    并且 我执行 "tnt block fork child --from theirs"
    那么 退出码应该是 1
    并且 错误输出应该包含 no block matches

  场景: 公开块只能 fork 不能当沙箱的根目录
    假如 我有一个 project
    并且 我有权限使用机群 pool
    并且 系统 project 发布了公开块 ubuntu
    当 我清空输出
    并且 我执行 "tnt box create web --block ubuntu"
    那么 退出码应该是 1
    并且 错误输出应该包含 can only be forked
    并且 沙箱 web 不存在

  场景: 系统 project 把块公开
    假如 我有一个 project
    并且 平台把 project main 标记成系统 project
    并且 我执行 "tnt block create rootfs"
    当 我清空输出
    并且 我执行 "tnt block public rootfs"
    那么 退出码应该是 0
    并且 输出应该包含 Block rootfs is public
    当 我清空输出
    并且 我执行 "tnt block show rootfs"
    那么 退出码应该是 0
    并且 输出应该包含 Access: public

  场景: 只有系统 project 能把块设成公开
    假如 我有一个 project
    并且 我执行 "tnt block create data"
    当 我清空输出
    并且 我执行 "tnt block public data"
    那么 退出码应该是 2
    并且 错误输出应该包含 unknown subcommand

  场景: 公开块不能删
    假如 我有一个 project
    并且 系统 project 发布了公开块 ubuntu
    当 我清空输出
    并且 我执行 "tnt block delete ubuntu"
    那么 退出码应该是 1
    并且 错误输出应该包含 only the system project

  场景: 系统 project 可以删自己的公开块
    假如 我有一个 project
    并且 平台把 project main 标记成系统 project
    并且 系统 project 发布了公开块 ubuntu
    当 我清空输出
    并且 我执行 "tnt block delete ubuntu"
    那么 退出码应该是 0
    并且 输出应该包含 Block ubuntu deleted

  # ------------------------------------------------------- 绑定成沙箱根目录

  # 沙箱的根块在创建沙箱的时候绑定：--block 指名，或者不指定时自动从公开块
  # rootfs fork 一个（名字和沙箱一样）。已经建好的沙箱不能换根。
  # 绑定不要求块空闲，挂在本机的块也能绑定；沙箱启动的时候才去挂载块，块
  # 不是 detached 就启动不了。
  场景: 沙箱可以拿块当根目录
    假如 我有一个 project
    并且 我有权限使用机群 pool
    并且 系统 project 发布了公开块 ubuntu
    并且 我执行 "tnt block fork root --from ubuntu"
    当 我清空输出
    并且 我执行 "tnt box create web --block root"
    那么 退出码应该是 0
    并且 输出应该包含 Box web created
    当 我清空输出
    并且 我执行 "tnt block show root"
    那么 退出码应该是 0
    并且 输出应该包含 State: attached
    并且 输出应该包含 Box: web

  场景: 不指定块时从 rootfs 公开块 fork 一个根块
    假如 我有一个 project
    并且 我有权限使用机群 pool
    并且 系统 project 发布了公开块 rootfs
    当 我清空输出
    并且 我执行 "tnt box create web"
    那么 退出码应该是 0
    并且 输出应该包含 Box web created
    当 我清空输出
    并且 我执行 "tnt block show web"
    那么 退出码应该是 0
    并且 输出应该包含 State: attached
    并且 输出应该包含 Box: web
    并且 输出应该包含 Parent: blk_

  场景: 用 --from 从公开块 fork 根块创建沙箱
    假如 我有一个 project
    并且 我有权限使用机群 pool
    并且 系统 project 发布了公开块 ubuntu
    当 我清空输出
    并且 我执行 "tnt box create web --from ubuntu"
    那么 退出码应该是 0
    并且 输出应该包含 Box web created
    当 我清空输出
    并且 我执行 "tnt block show web"
    那么 退出码应该是 0
    并且 输出应该包含 State: attached
    并且 输出应该包含 Box: web
    并且 输出应该包含 Parent: blk_
    当 我清空输出
    并且 我执行 "tnt block show ubuntu"
    那么 退出码应该是 0
    并且 输出应该包含 State: detached
    并且 输出不应该包含 Box:

  场景: 用 --from 从自己的块 fork 根块
    假如 我有一个 project
    并且 我有权限使用机群 pool
    并且 我执行 "tnt block create data --fs xfs"
    当 我清空输出
    并且 我执行 "tnt box create web --from data"
    那么 退出码应该是 0
    并且 输出应该包含 Box web created
    当 我清空输出
    并且 我执行 "tnt block show web"
    那么 退出码应该是 0
    并且 输出应该包含 State: attached
    并且 输出应该包含 Box: web
    并且 输出应该包含 FS: xfs
    并且 输出应该包含 Parent: blk_
    当 我清空输出
    并且 我执行 "tnt block show data"
    那么 退出码应该是 0
    并且 输出应该包含 State: detached
    并且 输出不应该包含 Box:

  场景: --from 和 --block 不能同时使用
    假如 我有一个 project
    并且 我有权限使用机群 pool
    并且 系统 project 发布了公开块 ubuntu
    当 我执行 "tnt box create web --block ubuntu --from ubuntu"
    那么 退出码应该是 2
    并且 错误输出应该包含 cannot be used together
    并且 沙箱 web 不存在

  场景: --from 指到不存在的块就建不了沙箱
    假如 我有一个 project
    并且 我有权限使用机群 pool
    当 我执行 "tnt box create web --from ghost"
    那么 退出码应该是 1
    并且 错误输出应该包含 no block matches
    并且 沙箱 web 不存在

  场景: 别的 project 的私有块不能用 --from
    假如 我有一个 project
    并且 我有权限使用机群 pool
    并且 我有另一个 project
    并且 我用另一个 project 执行 "tnt block create theirs"
    当 我清空输出
    并且 我执行 "tnt box create web --from theirs"
    那么 退出码应该是 1
    并且 错误输出应该包含 no block matches
    并且 沙箱 web 不存在

  场景: 自己也有叫 rootfs 的块时默认仍从公开 rootfs fork
    假如 我有一个 project
    并且 我有权限使用机群 pool
    并且 系统 project 发布了公开块 rootfs
    并且 我执行 "tnt block create rootfs --fs xfs"
    当 我清空输出
    并且 我执行 "tnt box create web"
    那么 退出码应该是 0
    并且 输出应该包含 Box web created
    并且 块 rootfs 的状态应该是 detached
    当 我清空输出
    并且 我执行 "tnt block show web"
    那么 退出码应该是 0
    并且 输出应该包含 State: attached
    并且 输出应该包含 Box: web
    并且 输出应该包含 FS: ext4
    并且 输出应该包含 Parent: blk_

  场景: 显式 --from rootfs 优先用自己的同名块
    假如 我有一个 project
    并且 我有权限使用机群 pool
    并且 系统 project 发布了公开块 rootfs
    并且 我执行 "tnt block create rootfs --fs xfs"
    当 我清空输出
    并且 我执行 "tnt box create web --from rootfs"
    那么 退出码应该是 0
    并且 输出应该包含 Box web created
    当 我清空输出
    并且 我执行 "tnt block show web"
    那么 退出码应该是 0
    并且 输出应该包含 State: attached
    并且 输出应该包含 Box: web
    并且 输出应该包含 FS: xfs
    并且 输出应该包含 Parent: blk_

  场景: 自己的多个同名块用 --from 指定会报歧义
    假如 我有一个 project
    并且 我有权限使用机群 pool
    并且 系统 project 发布了公开块 rootfs
    并且 我执行 "tnt block create rootfs"
    并且 我执行 "tnt block create rootfs"
    当 我清空输出
    并且 我执行 "tnt box create web --from rootfs"
    那么 退出码应该是 1
    并且 错误输出应该包含 names 2 blocks
    并且 沙箱 web 不存在

  场景: 一个块不能绑定给两个沙箱
    假如 我有一个 project
    并且 我有权限使用机群 pool
    并且 系统 project 发布了公开块 ubuntu
    并且 我执行 "tnt block fork root --from ubuntu"
    并且 我执行 "tnt box create web --block root"
    当 我清空输出
    并且 我执行 "tnt box create api --block root"
    那么 退出码应该是 1
    并且 错误输出应该包含 is bound to box web
    并且 沙箱 api 不存在

  场景: 绑定给沙箱的块不能删
    假如 我有一个 project
    并且 我有权限使用机群 pool
    并且 系统 project 发布了公开块 ubuntu
    并且 我执行 "tnt block fork root --from ubuntu"
    并且 我执行 "tnt box create web --block root"
    当 我清空输出
    并且 我执行 "tnt block delete root"
    那么 退出码应该是 1
    并且 错误输出应该包含 is bound to box web
    当 我清空输出
    并且 我执行 "tnt block show root"
    那么 输出应该包含 State: attached

  场景: 块跟着沙箱睡和醒
    假如 我有一个 project
    并且 我有权限使用机群 pool
    并且 系统 project 发布了公开块 ubuntu
    并且 我执行 "tnt block fork root --from ubuntu"
    并且 我执行 "tnt box create web --block root"
    当 我执行 "tnt box stop web"
    那么 退出码应该是 0
    并且 沙箱 web 的状态应该是 suspend
    并且 块 root 的状态应该是 detached
    当 我清空输出
    并且 我执行 "tnt block show root"
    那么 输出应该包含 Box: web
    当 我清空输出
    并且 我执行 "tnt box start web"
    那么 退出码应该是 0
    并且 输出应该包含 Box web started
    并且 块 root 的状态应该是 attached

  场景: 睡着的沙箱还绑着它的根块
    假如 我有一个 project
    并且 我有权限使用机群 pool
    并且 系统 project 发布了公开块 ubuntu
    并且 我执行 "tnt block fork root --from ubuntu"
    并且 我执行 "tnt box create web --block root"
    并且 我执行 "tnt box stop web"
    当 我清空输出
    并且 我执行 "tnt box create api --block root"
    那么 退出码应该是 1
    并且 错误输出应该包含 is bound to box web

  场景: 睡着的沙箱的根块也不能删
    假如 我有一个 project
    并且 我有权限使用机群 pool
    并且 系统 project 发布了公开块 ubuntu
    并且 我执行 "tnt block fork root --from ubuntu"
    并且 我执行 "tnt box create web --block root"
    并且 我执行 "tnt box stop web"
    当 我清空输出
    并且 我执行 "tnt block delete root"
    那么 退出码应该是 1
    并且 错误输出应该包含 is bound to box web

  场景: 沙箱删掉后块还在
    假如 我有一个 project
    并且 我有权限使用机群 pool
    并且 系统 project 发布了公开块 ubuntu
    并且 我执行 "tnt block fork root --from ubuntu"
    并且 我执行 "tnt box create web --block root"
    当 我执行 "tnt box delete web"
    那么 退出码应该是 0
    当 我清空输出
    并且 我执行 "tnt block show root"
    那么 退出码应该是 0
    并且 输出应该包含 State: detached
    并且 输出不应该包含 Box:
    当 我清空输出
    并且 我执行 "tnt box create api --block root"
    那么 退出码应该是 0
    并且 输出应该包含 Box api created

  场景: 没有 init 的块当不了根目录
    假如 我有一个 project
    并且 我有权限使用机群 pool
    并且 我把机器接入机群 pool
    并且 我启动 "tnt fleet node --sandbox stub"
    并且 节点已经连上平台
    并且 我执行 "tnt block create data"
    当 我清空输出
    并且 我执行 "tnt box create web --block data"
    那么 退出码应该是 0
    并且 沙箱 web 的状态应该是 error
    当 我清空输出
    并且 我执行 "tnt box events web"
    那么 退出码应该是 0
    并且 输出应该包含 no /sbin/init
    当 我执行 "tnt box delete web"
    并且 我清空输出
    并且 我执行 "tnt block show data"
    那么 输出应该包含 State: detached

  场景: 别的 project 不能拿我的块当根目录
    假如 我有一个 project
    并且 我有权限使用机群 pool
    并且 系统 project 发布了公开块 ubuntu
    并且 我执行 "tnt block fork root --from ubuntu"
    并且 我有另一个 project
    当 我清空输出
    并且 我用另一个 project 执行 "tnt box create theirs --block root"
    那么 退出码应该是 1
    并且 错误输出应该包含 no block matches

  场景: 指到不存在的块就建不了沙箱
    假如 我有一个 project
    并且 我有权限使用机群 pool
    当 我执行 "tnt box create web --block ghost"
    那么 退出码应该是 1
    并且 错误输出应该包含 no block matches

  # ------------------------------------------------------- 检查

  # inspect 报告已发布版本是否完整：head manifest 和它引用的每个 pack 都在
  # 对象存储里，大小和 manifest 说的一致。没有已发布版本的块也算完整：还
  # 没有什么可读的。
  场景: 检查块的已发布版本完整
    假如 我有一个 project
    并且 我有一个大小为 1M 的 ext4 镜像 "<dir>/source.raw"，写着 "first image"
    并且 我执行 "tnt block create data --size 1M"
    并且 我执行 "tnt block import data <dir>/source.raw"
    当 我清空输出
    并且 我执行 "tnt block inspect data"
    那么 退出码应该是 0
    并且 输出应该包含 Integrity:   ok
    当 我清空输出
    并且 我执行 "tnt block inspect data --json"
    那么 退出码应该是 0
    并且 输出应该包含 "ok": true

  场景: 没有已发布版本的块检查也是完整的
    假如 我有一个 project
    并且 我执行 "tnt block create data --size 1M"
    当 我清空输出
    并且 我执行 "tnt block inspect data"
    那么 退出码应该是 0
    并且 输出应该包含 Integrity:   ok (no published head)

  # ------------------------------------------------------- 挂到自己的电脑上

  # 真挂载要一台有 root 的 Linux 机器：内核 NBD、ext4/xfs，和能连到的对象
  # 存储（客户端直连平台签过名的 URL，不经过节点）。这些场景带着
  # @linux-root，默认不跑，在能挂的机器上开 TNT_TAG=@linux-root 跑。
  #
  # 挂载由后台 daemon 保持；umount 让 daemon 卸载文件系统、等最后一次发布
  # 落定、释放写者、块回到 detached。
  @linux-root
  场景: 把块挂到本机
    假如 我有一个 project
    并且 我执行 "tnt block create data --size 1G"
    当 我清空输出
    并且 我启动 "tnt block mount data <dir>/mnt"
    那么 输出应该包含 Mounted data at
    并且 块 data 的状态应该是 attached
    当 我清空输出
    并且 我执行 "tnt block umount <dir>/mnt"
    那么 退出码应该是 0
    并且 输出应该包含 Unmounted
    并且 块 data 的状态应该是 detached
    当 我停止它

  @linux-root
  场景: 挂着的块不能再挂一次
    假如 我有一个 project
    并且 我执行 "tnt block create data --size 1G"
    当 我启动 "tnt block mount data <dir>/mnt1"
    并且 输出应该包含 Mounted data at
    当 我清空输出
    并且 我执行 "tnt block mount data <dir>/mnt2"
    那么 退出码应该是 1
    并且 错误输出应该包含 is attached
    当 我执行 "tnt block umount <dir>/mnt1"
    并且 我停止它

  # 绑定时不要求块空闲：挂在本机的块也能绑定给沙箱；沙箱创建后立刻启动，
  # 启动时块不是 detached，所以起不来。本地卸载之后再 start 就起来了。
  @linux-root
  场景: 挂在本机的块能绑定给沙箱但沙箱启动不了
    假如 我有一个 project
    并且 我有权限使用机群 pool
    并且 我把机器接入机群 pool
    并且 我启动 "tnt fleet node --sandbox stub"
    并且 节点已经连上平台
    并且 我执行 "tnt block create data --size 1G"
    当 我启动 "tnt block mount data <dir>/mnt"
    并且 输出应该包含 Mounted data at
    当 我清空输出
    并且 我执行 "tnt box create web --block data"
    那么 退出码应该是 0
    并且 沙箱 web 的状态应该是 error
    当 我清空输出
    并且 我执行 "tnt box events web"
    那么 退出码应该是 0
    并且 输出应该包含 is attached
    当 我清空输出
    并且 我执行 "tnt block show data"
    那么 输出应该包含 Box: web
    并且 输出应该包含 State: attached
    当 我执行 "tnt block umount <dir>/mnt"
    并且 我清空输出
    并且 我执行 "tnt box start web"
    那么 退出码应该是 0
    并且 沙箱 web 的状态应该是 running
    并且 块 data 的状态应该是 attached
    当 我停止它

  @linux-root
  场景: 挂着的块不能删
    假如 我有一个 project
    并且 我执行 "tnt block create data --size 1G"
    当 我启动 "tnt block mount data <dir>/mnt"
    并且 输出应该包含 Mounted data at
    当 我清空输出
    并且 我执行 "tnt block delete data"
    那么 退出码应该是 1
    并且 错误输出应该包含 is attached
    当 我执行 "tnt block umount <dir>/mnt"
    并且 我停止它

  # 沙箱睡着，块回到 detached，可以挂到本机；挂载期间沙箱启动不了，等本机
  # 取消挂载之后再启动。
  @linux-root
  场景: 沙箱睡着时根块可以挂到本机，挂载期间沙箱启动不了
    假如 我有一个 project
    并且 我有权限使用机群 pool
    并且 我把机器接入机群 pool
    并且 我启动 "tnt fleet node --sandbox stub"
    并且 节点已经连上平台
    并且 系统 project 发布了公开块 ubuntu
    并且 我执行 "tnt block fork root --from ubuntu"
    并且 我执行 "tnt box create web --block root"
    并且 我执行 "tnt box stop web"
    并且 沙箱 web 的状态应该是 suspend
    当 我启动 "tnt block mount root <dir>/mnt"
    那么 输出应该包含 Mounted root at
    并且 块 root 的状态应该是 attached
    当 我清空输出
    并且 我执行 "tnt box start web"
    那么 退出码应该是 0
    并且 沙箱 web 的状态应该是 error
    当 我执行 "tnt block umount <dir>/mnt"
    并且 我清空输出
    并且 我执行 "tnt box start web"
    那么 退出码应该是 0
    并且 沙箱 web 的状态应该是 running
    并且 块 root 的状态应该是 attached
    当 我停止它

  @linux-root
  场景: 公开块不能挂到本机
    假如 我有一个 project
    并且 系统 project 发布了公开块 ubuntu
    当 我清空输出
    并且 我执行 "tnt block mount ubuntu <dir>/mnt"
    那么 退出码应该是 1
    并且 错误输出应该包含 can only be forked

  @linux-root
  场景: 系统 project 可以挂载自己的公开块
    假如 我有一个 project
    并且 平台把 project main 标记成系统 project
    并且 我执行 "tnt block create rootfs --size 1G"
    并且 我执行 "tnt block public rootfs"
    当 我清空输出
    并且 我启动 "tnt block mount rootfs <dir>/mnt"
    那么 输出应该包含 Mounted rootfs at
    并且 块 rootfs 的状态应该是 attached
    当 我清空输出
    并且 我执行 "tnt block umount <dir>/mnt"
    那么 退出码应该是 0
    并且 输出应该包含 Unmounted
    并且 块 rootfs 的状态应该是 detached
    当 我停止它

  @linux-root
  场景: 挂载命令返回后 daemon 在后台保持挂载
    假如 我有一个 project
    并且 我执行 "tnt block create data --size 1G"
    当 我执行 "tnt block mount data <dir>/mnt"
    那么 退出码应该是 0
    并且 输出应该包含 Mounted data at
    并且 块 data 的状态应该是 attached
    当 我清空输出
    并且 我执行 "tnt block umount <dir>/mnt"
    那么 退出码应该是 0
    并且 输出应该包含 Unmounted
    并且 块 data 的状态应该是 detached

  @linux-root
  场景: 没挂块的目录 umount 会报错
    假如 我有一个 project
    并且 我有 root
    当 我执行 "tnt block umount <dir>/nobody"
    那么 退出码应该是 1
    并且 错误输出应该包含 no block is mounted at

  @linux-root
  场景: 正常挂载时 --force 和普通 umount 一样
    假如 我有一个 project
    并且 我执行 "tnt block create data --size 1G"
    当 我执行 "tnt block mount data <dir>/mnt"
    那么 输出应该包含 Mounted data at
    当 我清空输出
    并且 我执行 "tnt block umount <dir>/mnt --force"
    那么 退出码应该是 0
    并且 输出应该包含 Unmounted
    并且 块 data 的状态应该是 detached

  @linux-root
  场景: 没挂块的目录 --force 什么都不用做
    假如 我有一个 project
    并且 我有 root
    当 我执行 "tnt block umount <dir>/nobody --force"
    那么 退出码应该是 0
    并且 输出应该包含 Nothing mounted at

  @linux-root
  场景: daemon 被杀掉之后 --force 把机器和块都收干净
    假如 我有一个 project
    并且 我执行 "tnt block create data --size 1G"
    当 我执行 "tnt block mount data <dir>/mnt"
    那么 输出应该包含 Mounted data at
    当 我杀掉 "<dir>/mnt" 的挂载 daemon
    并且 我清空输出
    并且 我执行 "tnt block umount <dir>/mnt --force"
    那么 退出码应该是 0
    并且 输出应该包含 Unmounted
    并且 块 data 的状态应该是 detached
    当 我清空输出
    并且 我执行 "tnt block mount data <dir>/mnt"
    那么 退出码应该是 0
    并且 输出应该包含 Mounted data at
    当 我执行 "tnt block umount <dir>/mnt"
    那么 退出码应该是 0

  # ------------------------------------------------------- 导出和导入

  # export 和 import 只处理已发布版本和 raw 稀疏镜像，不需要挂载，也不要求
  # Linux/root。导入的镜像必须和 export 的产物一一对应：大小和文件系统都
  # 要对得上；强制导入是整盘替换。

  场景: 导出没有已发布文件系统的块会失败
    假如 我有一个 project
    并且 我执行 "tnt block create data --size 1M"
    当 我清空输出
    并且 我执行 "tnt block export data <dir>/data.raw"
    那么 退出码应该是 1
    并且 错误输出应该包含 has no published filesystem to export

  场景: 导出块为 raw 稀疏镜像
    假如 我有一个 project
    并且 我有一个大小为 1M 的 ext4 镜像 "<dir>/source.raw"，写着 "first image"
    并且 我执行 "tnt block create data --size 1M"
    并且 我执行 "tnt block import data <dir>/source.raw"
    当 我清空输出
    并且 我执行 "tnt block export data <dir>/exported.raw"
    那么 退出码应该是 0
    并且 输出应该包含 Exported data to
    并且 输出应该包含 (1M virtual,
    并且 文件 "<dir>/exported.raw" 的大小应该是 1048576 字节
    并且 文件 "<dir>/exported.raw" 和 "<dir>/source.raw" 应该完全相同

  场景: 调整有已发布文件系统的块会更新虚拟大小
    假如 我有一个 project
    并且 我有一个大小为 1M 的 ext4 镜像 "<dir>/source.raw"，写着 "first image"
    并且 我执行 "tnt block create data --size 1M"
    并且 我执行 "tnt block import data <dir>/source.raw"
    当 我清空输出
    并且 我执行 "tnt block resize data --size 2M"
    那么 退出码应该是 0
    并且 输出应该包含 size=2M
    当 我清空输出
    并且 我执行 "tnt block export data <dir>/exported.raw"
    那么 退出码应该是 0
    并且 输出应该包含 (2M virtual,
    并且 文件 "<dir>/exported.raw" 的大小应该是 2097152 字节

  场景: 调整后还没增长的块拒绝 compact 和 import
    假如 我有一个 project
    并且 我有一个大小为 1M 的 ext4 镜像 "<dir>/source.raw"，写着 "first image"
    并且 我执行 "tnt block create data --size 1M"
    并且 我执行 "tnt block import data <dir>/source.raw"
    并且 我执行 "tnt block resize data --size 2M"
    当 我清空输出
    并且 我执行 "tnt block compact data"
    那么 退出码应该是 1
    并且 错误输出应该包含 waiting to grow
    当 我清空输出
    并且 我有一个大小为 2M 的 ext4 镜像 "<dir>/bigger.raw"，写着 "second image"
    并且 我执行 "tnt block import data <dir>/bigger.raw --force"
    那么 退出码应该是 1
    并且 错误输出应该包含 waiting to grow
    当 我清空输出
    并且 我执行 "tnt block export data <dir>/exported.raw"
    那么 退出码应该是 0
    并且 输出应该包含 (2M virtual,

  场景: 导出不会覆盖已有文件除非强制
    假如 我有一个 project
    并且 我有一个大小为 1M 的 ext4 镜像 "<dir>/source.raw"，写着 "first image"
    并且 我执行 "tnt block create data --size 1M"
    并且 我执行 "tnt block import data <dir>/source.raw"
    并且 我有一个大小为 16B 的文件 "<dir>/exported.raw"，内容是 "keep me"
    当 我清空输出
    并且 我执行 "tnt block export data <dir>/exported.raw"
    那么 退出码应该是 1
    并且 错误输出应该包含 pass --force to overwrite
    并且 文件 "<dir>/exported.raw" 的大小应该是 16 字节
    当 我清空输出
    并且 我执行 "tnt block export data <dir>/exported.raw --force"
    那么 退出码应该是 0
    并且 输出应该包含 Exported data to
    并且 文件 "<dir>/exported.raw" 和 "<dir>/source.raw" 应该完全相同

  场景: 导入 export 的 raw 镜像到空块
    假如 我有一个 project
    并且 我有一个大小为 1M 的 ext4 镜像 "<dir>/source.raw"，写着 "first image"
    并且 我执行 "tnt block create src --size 1M"
    并且 我执行 "tnt block import src <dir>/source.raw"
    并且 我执行 "tnt block export src <dir>/exported.raw"
    并且 我执行 "tnt block create dst --size 1M"
    当 我清空输出
    并且 我执行 "tnt block import dst <dir>/exported.raw"
    那么 退出码应该是 0
    并且 输出应该包含 Imported
    并且 输出应该包含 into dst (1M virtual,
    当 我清空输出
    并且 我执行 "tnt block export dst <dir>/roundtrip.raw"
    那么 退出码应该是 0
    并且 文件 "<dir>/roundtrip.raw" 和 "<dir>/exported.raw" 应该完全相同

  场景: 导入 xfs 镜像到 xfs 块
    假如 我有一个 project
    并且 我有一个大小为 1M 的 xfs 镜像 "<dir>/source.raw"，写着 "xfs image"
    并且 我执行 "tnt block create data --size 1M --fs xfs"
    当 我清空输出
    并且 我执行 "tnt block import data <dir>/source.raw"
    那么 退出码应该是 0
    并且 输出应该包含 into data (1M virtual,
    当 我清空输出
    并且 我执行 "tnt block export data <dir>/exported.raw"
    那么 退出码应该是 0
    并且 文件 "<dir>/exported.raw" 和 "<dir>/source.raw" 应该完全相同

  场景: 导入大小不一致的镜像会被拒绝
    假如 我有一个 project
    并且 我有一个大小为 1M 的 ext4 镜像 "<dir>/small.raw"，写着 "small image"
    并且 我执行 "tnt block create data --size 2M"
    当 我清空输出
    并且 我执行 "tnt block import data <dir>/small.raw"
    那么 退出码应该是 1
    并且 错误输出应该包含 same size
    当 我清空输出
    并且 我执行 "tnt block export data <dir>/exported.raw"
    那么 退出码应该是 1
    并且 错误输出应该包含 has no published filesystem to export

  场景: 导入文件系统不一致的镜像会被拒绝
    假如 我有一个 project
    并且 我有一个大小为 1M 的 ext4 镜像 "<dir>/ext4.raw"，写着 "ext4 image"
    并且 我有一个大小为 1M 的 xfs 镜像 "<dir>/xfs.raw"，写着 "xfs image"
    并且 我执行 "tnt block create ext4blk --size 1M"
    并且 我执行 "tnt block create xfsblk --size 1M --fs xfs"
    当 我清空输出
    并且 我执行 "tnt block import xfsblk <dir>/ext4.raw"
    那么 退出码应该是 1
    并且 错误输出应该包含 not an xfs filesystem image
    当 我清空输出
    并且 我执行 "tnt block import ext4blk <dir>/xfs.raw"
    那么 退出码应该是 1
    并且 错误输出应该包含 not an ext4 filesystem image

  场景: 导入不是 export 产物的文件会被拒绝
    假如 我有一个 project
    并且 我有一个大小为 1M 的文件 "<dir>/archive.tar"，内容是 "not a raw image"
    并且 我有一个大小为 16B 的文件 "<dir>/small.tar"，内容是 "not a raw image"
    并且 我执行 "tnt block create data --size 1M"
    当 我清空输出
    并且 我执行 "tnt block import data <dir>/archive.tar"
    那么 退出码应该是 1
    并且 错误输出应该包含 only accepts a raw image exported by tnt block export
    当 我清空输出
    并且 我执行 "tnt block import data <dir>/small.tar"
    那么 退出码应该是 1
    并且 错误输出应该包含 same size
    当 我清空输出
    并且 我执行 "tnt block import data <dir>/missing.raw"
    那么 退出码应该是 1
    并且 错误输出应该包含 open the import image
    当 我清空输出
    并且 我执行 "tnt block export data <dir>/exported.raw"
    那么 退出码应该是 1
    并且 错误输出应该包含 has no published filesystem to export

  场景: 向已有文件系统的块导入需要强制且完整替换
    假如 我有一个 project
    并且 我有一个大小为 1M 的 ext4 镜像 "<dir>/one.raw"，写着 "first image"
    并且 我有一个大小为 1M 的 ext4 镜像 "<dir>/two.raw"，写着 "second image"
    并且 我执行 "tnt block create data --size 1M"
    并且 我执行 "tnt block import data <dir>/one.raw"
    当 我清空输出
    并且 我执行 "tnt block import data <dir>/two.raw"
    那么 退出码应该是 1
    并且 错误输出应该包含 already has a published filesystem
    并且 错误输出应该包含 --force
    当 我清空输出
    并且 我执行 "tnt block export data <dir>/before.raw"
    那么 退出码应该是 0
    并且 文件 "<dir>/before.raw" 和 "<dir>/one.raw" 应该完全相同
    当 我清空输出
    并且 我执行 "tnt block import data <dir>/two.raw --force"
    那么 退出码应该是 0
    并且 输出应该包含 into data (1M virtual,
    当 我清空输出
    并且 我执行 "tnt block export data <dir>/after.raw"
    那么 退出码应该是 0
    并且 文件 "<dir>/after.raw" 和 "<dir>/two.raw" 应该完全相同

  场景: 导出和导入可以输出 JSON
    假如 我有一个 project
    并且 我有一个大小为 1M 的 ext4 镜像 "<dir>/source.raw"，写着 "first image"
    并且 我执行 "tnt block create data --size 1M"
    当 我清空输出
    并且 我执行 "tnt block import data <dir>/source.raw --json"
    那么 退出码应该是 0
    并且 输出应该包含 "block": "data"
    并且 输出应该包含 "size": 1048576
    当 我清空输出
    并且 我执行 "tnt block export data <dir>/exported.raw --json"
    那么 退出码应该是 0
    并且 输出应该包含 "block": "data"
    并且 输出应该包含 "size": 1048576
    并且 输出应该包含 "written":

  场景: 导出和导入需要块和文件参数
    假如 我有一个 project
    当 我执行 "tnt block export data"
    那么 退出码应该是 2
    并且 错误输出应该包含 usage: tnt block export <block> <file>
    当 我清空输出
    并且 我执行 "tnt block import data"
    那么 退出码应该是 2
    并且 错误输出应该包含 usage: tnt block import <block> <file> [--force]

  @linux-root
  场景: 挂着的块不能导入
    假如 我有一个 project
    并且 我有一个大小为 1G 的 ext4 镜像 "<dir>/source.raw"，写着 "first image"
    并且 我执行 "tnt block create data --size 1G"
    当 我启动 "tnt block mount data <dir>/mnt"
    并且 输出应该包含 Mounted data at
    当 我清空输出
    并且 我执行 "tnt block import data <dir>/source.raw --force"
    那么 退出码应该是 1
    并且 错误输出应该包含 is attached
    当 我执行 "tnt block umount <dir>/mnt"
    那么 退出码应该是 0
    当 我停止它
