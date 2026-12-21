# pkgbuilder v2 使用与配方编写文档

`pkgbuilder` 是 **FMPM v2 / FlmpLinux（MLFS 13.1 Multilib）** 的独立软件包构建器，纯 Go 实现，默认强制以非 root 用户运行。它负责从声明式 `recipe.toml` 拉取源码、校验完整性、在隔离目录中编译、通过 Go 标准库 `debug/elf` 自动提取 ELF `SONAME` 与符号版本依赖，并产出元数据置顶的标准 `.flp` v2 软件包。

## 1. 编译与安装

需要 **Go 1.19+** 工具链（无 CGO 依赖）：

```
cd pkgbuilder-v2
go mod tidy
go build -trimpath -ldflags="-s -w" -o pkgbuilder ./cmd/pkgbuilder
install -Dm755 pkgbuilder /usr/bin/pkgbuilder

```

运行单元测试：

```
go test -v ./...

```

## 2. CLI 命令参考

> 注意：命令行参数基于 Go 标准库 `flag`，**所有选项（如 `-o`、`--arch`）必须写在位置参数之前**。

| 命令 | 缩写 | 说明 | 
| ----- | ----- | ----- | 
| `pkgbuilder build [options] [recipe.toml]` | `b` | 根据配方构建 `.flp` v2 软件包（默认读取当前目录 `recipe.toml`） | 
| `pkgbuilder lint [recipe.toml]` | — | 仅解析并静态校验配方合法性，不执行下载和编译 | 
| `pkgbuilder inspect <file.flp>` | — | 仅读取 `.flp` 头部 `.FLP/meta.json` 与 `.FLP/files.tsv` 文件数，不解压完整包体 | 
| `pkgbuilder migrate [options] [PKGMETA]` | — | 安全解析旧版 Python 风格 `PKGMETA`（零 `exec`）并转换为 `recipe.toml` | 
| `pkgbuilder init [options]` | — | 生成基础 `recipe.toml` 模板 | 
| `pkgbuilder version` | `-v` | 输出版本号 | 

### `build` 常用选项

| 选项 | 默认值 | 说明 | 
| ----- | ----- | ----- | 
| `--arch <arch>` | `package.arch` | 指定目标架构（如 `x86_64`、`i386`、`aarch64`） | 
| `--all-arch` | `false` | 依次构建 `package.arch` 与所有 `[arch.<arch>]` 声明的架构 | 
| `-o <dir>` | `.` | `.flp` 输出目录 | 
| `--cache <dir>` | `$XDG_CACHE_HOME/pkgbuilder` | 源码包下载缓存目录（命中且 SHA256 一致时自动复用） | 
| `-j <N>` | CPU 核心数 | 传给 `$JOBS` 的并行编译线程数 | 
| `--no-strip` | `false` | 禁用构建后 `strip` 剥离调试符号 | 
| `--check` | `false` | 执行可选的 `[build].check` 测试阶段 | 
| `--keep-work` | `false` | 保留临时工作目录（`/tmp/pkgbuilder-*`）便于排错 | 
| `--allow-root` | `false` | 允许以 root 身份运行（默认拒绝，仅限 chroot/容器调试使用） | 

### `migrate` 与 `init` 选项

```
# 将旧版 PKGMETA 转换为 recipe.toml（-o - 输出到标准输出）
pkgbuilder migrate -o recipe.toml PKGMETA

# 快速生成新配方模板
pkgbuilder init -name foo -version 1.2.3 -o foo.recipe.toml

```

## 3. `recipe.toml` 完整字段规范

`pkgbuilder` 启用了严格字段校验：任何拼写错误或未定义字段都会在 `lint` / `build` 阶段直接报错。

### 3.1 `[package]` 基本元数据

| 字段 | 类型 | 必填 | 默认值 | 说明 | 
| ----- | ----- | ----- | ----- | ----- | 
| `name` | string | 是 | — | 包名，禁止包含空格、`/`、`:` | 
| `version` | string | 是 | — | 上游版本号（EVR 兼容，支持 `5.3-RC1`、`6.14.6.arch1` 等） | 
| `release` | int | 否 | `1` | 发行版打包修订号 | 
| `arch` | string | 否 | 宿主机架构 | 主架构（`x86_64` / `i386` / `aarch64` / `noarch`） | 
| `description` | string | 否 | `""` | 简短描述 | 
| `homepage` | string | 否 | `""` | 项目主页 URL | 
| `licenses` | string\[\] | 否 | `[]` | SPDX 许可证列表（如 `["GPL-2.0-or-later", "LGPL-2.0-or-later"]`） | 
| `tags` | string\[\] | 否 | `[]` | 分类标签，供软件商店/PackageKit 检索 | 
| `builder` | string | 否 | `""` | 维护者/构建者标识 | 
| `essential` | bool | 否 | `false` | 是否为核心系统包（`fmpm` 绝对禁止卸载） | 
| `multi_arch` | string | 否 | `"none"` | 多架构策略：`none`（互斥）、`same`（库共存）、`foreign`（工具跨架构满足） | 
| `impact` | string | 否 | `"none"` | 更新影响级别：`none` / `session` / `reboot` / `critical_runtime` | 
| `backup` | string\[\] | 否 | `[]` | 需受三方 `.fmnew` 合并保护的配置文件绝对路径（如 `["/etc/foo.conf"]`） | 
| `notices` | string\[\] | 否 | `[]` | 安装或升级完成后展示给用户的纯文本提示 | 

### 3.2 `[[sources]]` 源码来源（可声明多个）

| 字段 | 类型 | 说明 | 
| ----- | ----- | ----- | 
| `url` | string | 支持 `https://`、`http://`、`git+https://...` 或相对 `recipe.toml` 的本地文件/目录 | 
| `sha256` | string | **HTTP/HTTPS 源必填**，下载前强制校验，不匹配则中止 | 
| `ref` | string | 仅 `git+` 生效：指定检出的 tag、分支或 commit SHA | 
| `filename` | string | 自定义保存到源码目录的文件/目录名 | 
| `no_extract` | bool | 为 `true` 时保留原始压缩包不自动解压（默认自动解压 `.tar.*` / `.zip`，带防 ZipSlip 路径穿越检查） | 
| `skip_verify` | bool | 显式跳过 HTTP 源 SHA256 校验（仅建议调试或迁移过渡使用） | 

### 3.3 `[depends]` 依赖与关系

| 字段 | 类型 | 说明 | 
| ----- | ----- | ----- | 
| `build` | string\[\] | 编译期依赖（供 CI / FUR 临时安装） | 
| `run` | string\[\] | 手写运行时依赖（如脚本解释器、数据包；ELF 动态库依赖会自动探测并合并） | 
| `opt` | `{pkg, reason}[]` | 可选依赖及用途说明 | 
| `provides` | string\[\] | 手写虚拟能力提供项（与自动探测的 `DT_SONAME` 自动去重合并） | 
| `conflicts` | string\[\] | 冲突包约束 | 
| `replaces` | string\[\] | 替代旧包约束 | 

### 3.4 `[build]` 构建配置与预设模板

| 字段 | 类型 | 默认值 | 说明 | 
| ----- | ----- | ----- | ----- | 
| `system` | string | `"custom"` | 内置构建模板：`autotools`、`cmake`、`meson`、`go`、`cargo`、`custom` | 
| `out_of_tree` | bool | `false` | 为 `true` 时在独立 `$BUILDDIR` 执行 `configure`/`compile`/`install`（适合 GCC、Glibc、CMake、Meson） | 
| `subdir` | string | 自动探测 | 当源码解压出多个顶层目录时，手动指定进入哪个子目录 | 
| `strip` | bool | `true` | 是否自动对产物中的可执行文件与 `.so` 执行 `strip` | 
| `auto_elf_deps` | bool | `true` | 是否启用纯 Go `debug/elf` 自动探测 `SONAME` 与符号版本 | 
| `libdir` | string | `"/usr/lib"` | 默认库安装路径（`i386` 变体默认自动切为 `"/usr/lib32"`） | 
| `env` | table | `{}` | 注入构建阶段的额外环境变量 | 
| `prepare` / `configure` / `compile` / `check` / `install` | string | 由 `system` 提供 | 多行 Bash 脚本，自动以 `set -euo pipefail` 执行，显式填写时覆盖模板默认值 | 

### 3.5 `[arch.<arch>]` 多架构变体覆盖

在同一份 `recipe.toml` 中通过 `[arch.i386]` 声明 32 位变体，即可用 `--all-arch` 一次产出双架构包：

| 字段 | 类型 | 说明 | 
| ----- | ----- | ----- | 
| `libdir` | string | 覆盖 `$LIBDIR`（`i386` 默认 `/usr/lib32`） | 
| `strip_non_lib` | bool | `i386` 默认 `true`：自动移除产物中的 `/usr/bin`、`/usr/sbin`、`/usr/include`、`/usr/share`、`/bin`、`/sbin`，避免与 64 位主包冲突 | 
| `env` | table | 合并/覆盖构建环境变量（如 `CC = "gcc -m32"`、`PKG_CONFIG_PATH = "/usr/lib32/pkgconfig"`） | 
| `prepare` / `configure` / `compile` / `install` | string | 覆盖对应阶段脚本 | 

### 3.6 `post_commit`（可选逃生舱）

顶层字段 `post_commit = """..."""` 用于极少数无法通过 `sysusers.d` / `tmpfiles.d` / 系统路径触发器表达的非致命收尾动作，写入 `.FLP/post_commit`（严禁出现 `pre_*` 脚本）。

## 4. 构建环境变量与内置模板

所有阶段脚本均可用以下自动注入变量：

| 变量 | 含义 | 
| ----- | ----- | 
| `$PKGNAME` / `$PKGVER` / `$PKGREL` / `$PKGARCH` | 当前包的名称、版本、修订号、目标架构 | 
| `$SRCDIR` | 解压后的源码目录 | 
| `$BUILDDIR` | 构建目录（`out_of_tree = false` 时等于 `$SRCDIR`，否则为独立 `build/` 目录） | 
| `$PKGDIR` / `$DESTDIR` | 虚拟安装根目录（打包后直接映射为系统 `/`） | 
| `$LIBDIR` | 目标库目录（`/usr/lib` 或 `/usr/lib32`） | 
| `$JOBS` | 并行编译线程数 | 
| `$RECIPEDIR` | `recipe.toml` 所在目录（便于引用随配方存放的补丁或配置文件） | 

内置 `system` 模板默认命令：

| `system` | `configure` | `compile` | `install` | 
| ----- | ----- | ----- | ----- | 
| `autotools` | `./configure`（或 `$SRCDIR/configure`）`--prefix=/usr --libdir=$LIBDIR` | `make -j$JOBS` | `make DESTDIR=$PKGDIR install` | 
| `cmake` | `cmake -S $SRCDIR -B $BUILDDIR -DCMAKE_INSTALL_PREFIX=/usr -DCMAKE_INSTALL_LIBDIR=${LIBDIR#/usr/} -DCMAKE_BUILD_TYPE=Release` | `cmake --build $BUILDDIR -j$JOBS` | `DESTDIR=$PKGDIR cmake --install $BUILDDIR` | 
| `meson` | `meson setup $BUILDDIR $SRCDIR --prefix=/usr --libdir=$LIBDIR --buildtype=release` | `ninja -C $BUILDDIR -j$JOBS` | `DESTDIR=$PKGDIR ninja -C $BUILDDIR install` | 
| `go` | — | `go build -trimpath -o $BUILDDIR/$PKGNAME .` | `install -Dm755 $BUILDDIR/$PKGNAME $PKGDIR/usr/bin/$PKGNAME` | 
| `cargo` | — | `cargo build --release --locked` | `install -Dm755 target/release/$PKGNAME $PKGDIR/usr/bin/$PKGNAME` | 

## 5. 自动 ELF 依赖探测与静态 Lint

### 5.1 纯 Go ELF 扫描（`internal/elfscan`）

不依赖外部 `ldd` 或 `readelf`，直接通过 Go `debug/elf` 解析 `$PKGDIR` 内每个 ELF 文件：

* 识别 `EM_X86_64`（`x86_64`）、`EM_386`（`i386`）、`EM_AARCH64`（`aarch64`）、`EM_RISCV`（`riscv64`/`riscv32`）。

* 提取 `DT_SONAME` 写入 `provides`（如 `libz.so.1(x86_64)`）。

* 提取 `DT_NEEDED` 并解析 `.gnu.version_r`（`SHT_GNU_VERNEED`），取每个依赖库要求的最高 GNU 符号版本，生成如 `libc.so.6(GLIBC_2.44)(x86_64)` 的精确依赖，防止低版本运行库“假满足”。

* 自动过滤包内自满足依赖（同一包既提供 `.so` 又包含链接该 `.so` 的二进制时，不会自依赖）。

### 5.2 封包前静态 Lint

* 拦截空的 `$PKGDIR`。

* 拦截不在 FHS 白名单内的顶层目录（仅允许 `bin`、`boot`、`etc`、`lib`、`lib32`、`lib64`、`opt`、`sbin`、`srv`、`usr`、`var`），同时严禁产物中出现保留路径 `.FLP/`。

* 若产物包含 `/etc` 下的普通文件但未写入 `package.backup`，自动输出警告提醒。

## 6. 从旧版 `PKGMETA` 迁移指南

对于存量的 Python 风格 `PKGMETA`，使用内置零 `exec` 迁移器批量转换：

```
# 单个转换
pkgbuilder migrate -o recipe.toml PKGMETA

# 批量转换目录树下所有 PKGMETA
find /path/to/recipes -name PKGMETA -exec sh -c '
  dir=$(dirname "$1")
  pkgbuilder migrate -o "$dir/recipe.toml" "$1"
' _ {} \;

```

转换后建议顺手检查 3 处：

1. **补全 `sha256`**：旧版 `PKGMETA` 无校验和，迁移器会给 HTTP 源临时标记 `skip_verify = true` 并给出警告，建议补上 `sha256` 后移除 `skip_verify`。

2. **拆分构建阶段**：旧版 `BUILD` 列表会整体落在 `[build].compile`，若源码符合标准构建系统，直接改成 `system = "autotools"` / `"meson"` / `"cmake"` 会更简洁。

3. **路径变量统一**：把旧脚本里的 `../dist` 替换为 `$PKGDIR`（或 `$DESTDIR`）。

## 7. 典型配方实战示例

### 7.1 MLFS 双架构 C 库（Out-of-tree Autotools）

```
[package]
name = "xz"
version = "5.8.1"
release = 1
description = "XZ Utils data compression library and tools"
homepage = "https://tukaani.org/xz/"
licenses = ["0BSD", "GPL-2.0-or-later"]
tags = ["core", "compression"]
multi_arch = "same"
impact = "none"

[[sources]]
url = "https://github.com/tukaani-project/xz/releases/download/v5.8.1/xz-5.8.1.tar.xz"
sha256 = "0b54f79df8fbebf965fbda3f114295843b5e3866c563a19833a4475a6d37927e"

[depends]
build = ["gcc", "make"]

[build]
system = "autotools"
out_of_tree = true
configure = "$SRCDIR/configure --prefix=/usr --libdir=$LIBDIR --disable-static"

[arch.i386]
libdir = "/usr/lib32"
env = { CC = "gcc -m32", CXX = "g++ -m32", PKG_CONFIG_PATH = "/usr/lib32/pkgconfig" }

```

### 7.2 Meson + `i386` 交叉配置文件

```
[package]
name = "kmod"
version = "34.2"
release = 1
description = "Linux kernel module handling utilities and library"
licenses = ["GPL-2.0-or-later", "LGPL-2.1-or-later"]
tags = ["core", "system"]
multi_arch = "same"
impact = "reboot"

[[sources]]
url = "https://www.kernel.org/pub/linux/utils/kernel/kmod/kmod-34.2.tar.xz"
sha256 = "..."

[depends]
build = ["meson", "ninja", "pkgconf"]

[build]
system = "meson"
out_of_tree = true

[arch.i386]
libdir = "/usr/lib32"
configure = "meson setup $BUILDDIR $SRCDIR --cross-file lib32 --prefix=/usr --libdir=/usr/lib32 --buildtype=release -Dtools=false"

```

### 7.3 Go 静态单二进制工具

```
[package]
name = "pkgbuilder"
version = "2.0.0"
release = 1
description = "FMPM v2 package builder"
homepage = "https://github.com/flmpst/pkgbuilder"
licenses = ["MIT"]
tags = ["dev", "flmp"]
multi_arch = "foreign"

[[sources]]
url = "git+https://github.com/flmpst/pkgbuilder"
ref = "v2.0.0"

[depends]
build = ["go"]

[build]
system = "go"
env = { CGO_ENABLED = "0" }
compile = "go build -trimpath -ldflags='-s -w' -o $BUILDDIR/$PKGNAME ./cmd/pkgbuilder"

```