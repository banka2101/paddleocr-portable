# PaddleOCR Portable · 飞桨批量 OCR 便携版 EXE

将扫描件、手机照片和 PDF 批量转换为 Markdown，让 AI Agent 直接使用文档中的文字、表格和公式。

本项目调用百度 AI Studio 托管的 **PaddleOCR-VL 系列文档解析模型**。设计目标是把 OCR 领域领先的文档识别能力接入日常 Agent 工作流，给以文本处理为主、视觉能力有限的模型补充文档输入，例如将 OCR 结果交给 DeepSeek 分析、问答或整理。

**Windows 便携 EXE · 图形界面 + 命令行 · 软件目录内存储 · MIT**

![主界面](docs/images/main.png)

## 下载与运行

从 [Releases](https://github.com/banka2101/paddleocr-portable/releases/latest) 下载 Windows x64 便携 ZIP，解压后双击 `PaddleOCR.exe`。

- 无需安装 .NET、Python 或本地 OCR 模型。
- 桌面界面使用 Microsoft Edge WebView2。系统需要已有 WebView2 运行时。
- Windows 11 24H2 及更新版本双击启动时不分配控制台。旧版 Windows 可能显示控制台窗口。
- 识别时需要网络和用户自己的百度 AI Studio 访问令牌。配额及接口限制以百度平台为准。
- 建议解压到有写入权限的文件夹。配置、界面缓存和默认导出文件都保存在该目录。

## 使用方法

1. 在「设置」填写 [百度 AI Studio 访问令牌](https://aistudio.baidu.com/account/accessToken)。
2. 点击上传框或「添加文件」，多选照片或 PDF。也可以拖入文件，或添加文件夹。
3. 勾选需要的文件，识别选中项或全部文件。队列支持调整顺序，失败项可单独重试。
4. 预览 Markdown，复制选中文件或全部文件的 Markdown，或导出到同目录的 `exports`。

支持 JPG、JPEG、PNG、WEBP、BMP、TIFF、PDF。HEIC/HEIF 需要先转为 JPG。最终支持范围、单文件大小和页数限制由百度接口决定。

![识别演示](docs/images/recognition.png)

## 设置

- 模型名默认显示 `PaddleOCR-VL-1.6`。百度发布新版本后，可自行填入官方 API 示例中的模型名。
- 令牌默认遮挡，点击眼睛可以查看。输入框支持右键复制、粘贴和全选。
- 「高级设置」支持粘贴整段 Python 示例、MCP 配置或命令，从中提取令牌。识别后需保存设置。
- 支持跟随系统、浅色和深色，主题保存在软件目录。
- 「纠正方向」和「展平页面」调用百度云端预处理参数，计算在百度服务器完成。

![设置界面](docs/images/settings.png)

百度平台可以查看模型和 API 示例，以下为平台界面截图。页面信息和额度以实际账户为准。此处可以点击“复制代码”在工具中自动识别 API Key 令牌。

![百度平台 API 入口](docs/images/baidu-api.png)

## 命令行与 AI Agent

同一个 EXE 支持终端调用。具备本机命令执行能力的 Agent 可以直接运行命令，读取标准输出、标准错误和退出码，实现 OCR 工作流。

在 EXE 所在文件夹运行以下 PowerShell 示例。带空格的路径用引号包裹。

```powershell
.\PaddleOCR.exe --help
.\PaddleOCR.exe auth status

# 文件夹按自然文件名排序，导出合并 Markdown
.\PaddleOCR.exe ocr --dir '.\待识别' --out '.\合并.md'

# 返回逐文件结构化结果，适合 Agent 读取
.\PaddleOCR.exe ocr --format json '.\待识别\1.jpg' '.\待识别\2.jpg'

# 覆盖当前设置中的模型名
.\PaddleOCR.exe ocr --model 'PaddleOCR-VL-1.6' --dir '.\待识别' --format json
```

JSON 输出按输入顺序包含每个文件的 `file` 和 `markdown`，失败时包含 `error`。未指定 `--out` 时结果写到标准输出，诊断写到标准错误。

| 退出码 | 含义 |
| --- | --- |
| 0 | 全部成功 |
| 1 | 全部失败，或认证、配置、输出错误 |
| 2 | 命令参数错误 |
| 3 | 部分文件成功，保留成功结果 |

`--dir` 可重复，读取目录的直接子文件。显式文件参数按给定顺序追加。选项放在文件参数之前。`--workers` 支持 1–4，默认 2。`--orientation=false` 关闭云端方向纠正，`--unwarp` 开启页面展平，`--charts` 开启图表识别。

Agent 可以复用界面保存的令牌，或通过进程环境变量 `PADDLEOCR_ACCESS_TOKEN` 提供临时令牌。`auth import` 从标准输入接收令牌或完整示例，仅输出令牌掩码。

设置中的「复制命令」通过 `os.Executable()` 获取用户当前运行的 EXE 路径。界面显示的绝对路径随软件位置变化，源码和发行版使用通用路径示例。

## 数据与卸载

| 位置 | 内容 |
| --- | --- |
| `paddleocr.settings.json` | 用户令牌、模型和主题 |
| `.runtime/` | WebView2 加载器、缓存及临时运行数据 |
| `exports/` | 界面中手动导出的 Markdown |

令牌按用户选择以明文保存在软件目录。请自行保管配置文件。项目和发行 ZIP 均不包含开发者令牌或用户配置。旧版加密令牌可读取，重新保存设置后转换为明文。

照片经 HTTPS 提交百度识别。OCR 正文由百度返回，程序将结果按顺序合并。输出可能包含百度生成的图片引用，当前版本仅导出文本。用户可将结果交给其他 LLM 继续处理。

关闭软件后删除便携目录即可卸载。Windows 自身的运行记录由系统管理。命令行显式指定的外部输出路径由调用者决定。未导出的队列和结果随窗口关闭清空。

## 从源码构建

使用 Go 1.24 或更新版本，在 `src` 目录中执行。

```powershell
go test ./...
go build -trimpath -ldflags "-s -w" -o ../PaddleOCR.exe .
```

图标、HTML/CSS/JavaScript、图标字体、微软 WebView2 加载器和 Windows 清单嵌入 EXE。应用代码使用 Go 标准库与 Windows 系统接口。修改图标或清单后，用安装了 Pillow 的 Python 执行 `python -B src/tools/make_icon.py` 重新生成 Windows 资源文件。

## 许可证与相关项目

本项目原创代码使用 [MIT](LICENSE)。内嵌第三方组件保留各自许可证，详见 [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md)。PaddleOCR 模型和百度在线服务受其各自许可证及服务条款约束。

- [PaddleOCR 官方项目](https://github.com/PaddlePaddle/PaddleOCR)
- [百度 PaddleOCR 在线平台](https://aistudio.baidu.com/paddleocr)
- [百度异步 API 文档](https://ai.baidu.com/ai-doc/AISTUDIO/fml7mozw5)
