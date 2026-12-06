# pkgbuilder v2

面向 **FMPM v2 / FlmpLinux (MLFS 13.1 Multilib)** 的独立软件包构建器（纯 Go，默认非 root 沙箱运行）。

## 核心特性
- **声明式 `recipe.toml` 配方**：支持 `autotools` / `cmake` / `meson` / `go` / `cargo` / `custom` 模板与 `out_of_tree = true`（原生适配 GCC/Glibc 等独立构建目录）。
- **原生多架构（`package:arch`）**：支持 `x86_64` 与 `i386` 变体覆盖；构建 `i386` 变体时默认自动剥离 `/usr/bin`、`/usr/include`、`/usr/share`，避免与 64 位主包冲突。
- **零外部工具自动 ELF 依赖探测**：使用 Go 标准库 `debug/elf` 自动提取 `DT_SONAME`、`DT_NEEDED` 及 `.gnu.version_r` 符号版本（如 `libc.so.6(GLIBC_2.44)(x86_64)`）。
- **标准 `.flp` v2 封包**：单层 `tar.zst`，严格置顶 `.FLP/meta.json` 与 `.FLP/files.tsv`，完整保留 `Uid/Gid`、硬链接、`setuid/setgid/sticky` 权限位与合法隐藏文件，自动计算 `install_size` 与文件 SHA256。
- **旧版 `PKGMETA` 迁移器**：内置零 `exec` 安全解析器，一键将旧版 Python 风格 `PKGMETA` 转为 `recipe.toml`。

## 快速使用

```bash
# 编译
go build -o pkgbuilder ./cmd/pkgbuilder

# 校验配方
pkgbuilder lint examples/zlib.recipe.toml

# 构建当前架构（默认 x86_64）
pkgbuilder build examples/zlib.recipe.toml

# 构建指定架构或全部声明架构
pkgbuilder build --arch i386 examples/zlib.recipe.toml
pkgbuilder build --all-arch examples/zlib.recipe.toml

# 检查生成的 .flp 包元数据（仅读取头部，不解压完整包体）
pkgbuilder inspect zlib-1.3.1-1-x86_64.flp

# 从旧版 PKGMETA 迁移
pkgbuilder migrate PKGMETA -o recipe.toml
```
