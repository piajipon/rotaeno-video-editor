# Rotaeno 视频编辑器

把 Rotaeno 的游戏录屏加工成“观众友好”的成品视频：自动还原每一帧的旋转角度、把画面转正并裁成圆形，
再叠加旋转轨迹、音频可视化和背景图，最后输出成带原声音轨的 MP4。

所有参数都在界面上实时调整，改完立刻能在左侧预览。

---

## 1. 这个项目在做什么

Rotaeno 是手机上的音乐游戏，判定线会随手机倾斜旋转。录屏时如果直接录制，观众看到的画面一直在乱转；
如果开启游戏的“直播模式”，画面四角会画出纯色色块，用来记录当前旋转角度。

本程序做的事：

1. **解析**：从录屏四角的色块反解出每一帧的旋转角度，同时读出每一帧的时间戳、解码音轨做频谱分析；
2. **合成**：按角度把原画面转正，叠加圆环、旋转轨迹、音频可视化、背景；
3. **输出**：把合成结果按 **原视频的帧时间** 编码成 H.264 + 原声 AAC 的 MP4。

### 数据流

```
录屏 mp4 ──┬─ ffmpeg 裁四角色块 ──► 逐帧角度
           ├─ ffprobe 读 packet pts ─► 逐帧时间
           └─ ffmpeg 解码音轨 ──► PCM ──► FFT ──► 逐帧频谱
                              │
                              ▼
        渲染（背景 → 音频环 → 圆环/轨迹 → 视频 → 圆环/轨迹）
                              │
                              ▼
        ffmpeg（rawvideo 管道 → libx264 + 原声混流）──► 成品 mp4
```

三条解析任务**并行**执行，界面上的“可预览帧数”取三者的最小值，所以进度一定是均匀上涨的。

---

## 2. 运行环境

同一套源码可以编译出 **Windows** 和 **macOS** 两个平台的可执行程序
（Linux 没有正式支持，但代码能编译通过）。

| 项目 | Windows | macOS |
| --- | --- | --- |
| 系统 | Windows 10 / 11（64 位） | macOS 11+（Apple 芯片或 Intel） |
| 编译脚本 | `build.bat` | `build.sh` |
| 发布形态 | 一个文件夹（exe + `ffmpeg\`） | `Rotaeno视频编辑器.app` |
| 配置位置 | exe 旁边的 `config.json` | `~/Library/Application Support/Rotaeno视频编辑器/config.json` |
| 详细说明 | 本文档 | [编译说明-macOS.md](编译说明-macOS.md) |

两个平台共同的要求：

| 项目 | 说明 |
| --- | --- |
| 图形 | 需要**支持 OpenGL 2.1 的显卡驱动**（GUI 框架 Fyne 的硬性要求） |
| ffmpeg | 必须是**完整版**（`ffmpeg` + `ffprobe`），放在可执行文件同级的 `ffmpeg\` 目录里，打包时会自动复制 |
| 运行库 | **不需要** .NET / Python / Java / VC++ 运行库 / DirectX / 联网 |
| 字体 | 界面中文需要系统里有中文字体；`.ttc` 字体集合会自动抽出其中的第一个字体再使用 |

### 2.1 exe 依赖哪些系统库

用 PE 导入表查过发布版 exe，只依赖下面这些 DLL，**全部是 Windows 自带的**：

```
KERNEL32.dll  USER32.dll  GDI32.dll  SHELL32.dll  OPENGL32.dll  msvcrt.dll
```

* `msvcrt.dll` 是 Windows 自带的旧版 C 运行库（不是需要另外安装的 `vcruntime140.dll`）；
* `OPENGL32.dll` 每台 Windows 都有，但它本身只是 OpenGL **1.1** 的实现，
  真正的高版本 OpenGL（Fyne 需要 2.1+）由**显卡驱动**提供；
* 没有任何 .NET / Java / Python / DirectX / WebView2 依赖，程序是单个 exe + 一个 ffmpeg 目录。

### 2.2 什么情况下会缺少 OpenGL 2.1

`OPENGL32.dll` 永远存在，所以程序一定能启动，但**创建窗口**时会失败：

| 情况 | 原因 |
| --- | --- |
| 刚重装系统、还没装显卡驱动 | 用的是“Microsoft 基本显示适配器”，只有 OpenGL 1.1 |
| 在**远程桌面（RDP）**里运行 | 远程会话的虚拟显示适配器通常只提供 OpenGL 1.1 |
| 虚拟机（VMware / VirtualBox / Hyper-V） | 没开 3D 加速，或宿主机没有可用 GPU |
| Windows Server / LTSC 精简系统 | 图形组件被裁剪 |
| 显卡驱动损坏、版本过旧、被系统禁用 | 驱动回退到基本显示适配器 |
| 十年以上的老显卡 / 老驱动 | 驱动最高只到 OpenGL 1.4~2.0 |

**为什么没有把 OpenGL 一起打包**：Windows 的 OpenGL 只能由显卡驱动提供，
绕过它只能用 Mesa3D 的软件渲染版 `opengl32.dll`（llvmpipe）。但 app-local 的
`opengl32.dll` 会**优先于系统驱动**被加载，一旦放进包里，所有机器都会被迫走软件渲染。
所以这里选择“明确报错 + 给出解决办法”，而不是捆绑软件渲染。

程序对这种情况做了兜底（`startup.go`）：启动失败时不会静默退出，而是

1. 在程序目录写一个 `启动失败.txt` 记录原因；
2. 弹出系统消息框，说明“更新显卡驱动 / 别用远程桌面 / 虚拟机开 3D 加速”，
   并告诉你 `启动失败.txt` 的位置。

### 2.3 字体

Fyne 自带字体（Inter / Noto Sans / DejaVu）**没有任何中文字形**，界面中文必须靠系统字体。
查找顺序（`theme.go`）：

```
可执行文件目录的 font.ttf / font.otf / font.ttc
  → C:\Windows\Fonts 与 %LOCALAPPDATA%\Microsoft\Windows\Fonts（Windows）
  → /System/Library/Fonts 等（macOS）
  → Fyne 默认字体（中文会显示成方块）
```

两点实现细节：

* Fyne 内部用 `font.ParseTTF` 解析主题字体，而 `.ttc` 是字体集合，会报
  `collections not allowed`。macOS 的中文（苹方、宋体）和 Windows 的微软雅黑都是 `.ttc`，
  所以 `extractTTFFace()` 会先把集合里的第一个字体重新拼成独立的 TTF 再交给 Fyne。
* 一个中文字体都找不到时，程序会弹窗告诉用户两种解决办法（放 `font.ttf` / 装语言包）。

> 系统字体（微软雅黑、等线、宋体…）是微软授权字体，不允许随第三方程序再分发，
> 所以发布包没有内置字体。想内置的话，放一个开源中文字体（如 Noto Sans SC）并改名为
> `font.ttf` 到可执行文件旁边即可，它会优先生效（记得一并附上字体的 LICENSE）。

---

## 3. 使用流程

1. 双击运行程序。
   - 启动时**不会自动加载视频**：左侧预览框直接显示当前的背景和圆环，“选择视频”按钮高亮。
2. 点 **视频设置 → 选择视频**，选一段录屏。
   - 状态栏出现解析进度条和“正在解析视频：已解析 / 总数（百分比）”，
     进度条滑块也会随解析**实时放开**已解析到的帧；想换视频点“停止解析”。
   - 只有**解析到的帧才能预览**，因为旋转轨迹、音频可视化依赖更早的帧数据。
3. 用进度条 / `<` `>` 在预览区查看效果，同时在右侧调整参数。
4. 解析完成后 **输出视频** 按钮才会亮起。点击 → 选择保存路径 → 开始输出。
   - 输出时左侧实时显示当前帧与画面，按钮变成 **中断输出**，其它控件全部禁用。
   - 中断是安全的：杀掉编码进程、删除半成品，不会覆盖已有文件，之后所有编辑立即解禁。
5. 关闭窗口时，当前所有配置写入 `config.json`。

---

## 4. 配置项说明

所有长度单位都是**输出视频的像素**，时间单位是**秒**，角度单位是**度**，颜色用 R/G/B/A
（A 即透明度，0 全透明、255 不透明）。

### 4.1 视频设置

| 配置 | 说明 |
| --- | --- |
| 输出视频宽度 / 高度 | 最终视频的分辨率，默认 1920×1080 |
| 旋转原视频 | 录制时画面就转过的情况一次性转正：不旋转 / 顺时针 90° / 逆时针 90° / 旋转 180°（单选，不可叠加）。**图像和四角色块的读取方向会同时改变**，切换后会自动重新解析视频。视频自带旋转标记（手机录横屏常见）时，程序已经按标记自动转正，这个选项是在**此基础上再转**；标记不规范（有的录屏 App 会写反）时才需要手动补一个 |
| 视频缩放倍率 | 原画面的绘制倍率，**越小画面越小**（0.7 表示按原尺寸的 70% 绘制） |
| 视频透明度 | 0-255 |
| 主视频音量 | 0-200%（默认 100%）。只影响输出视频里主视频的音轨；音频可视化仍然按原音量分析 |
| 中心点偏移 X / Y | 像素，默认 0。主视频、圆环、轨迹、音频可视化**一起平移**（例如主视频画面偏左时用它把整套图形对齐）。X 正数向右，**Y 正数向上** |
| 视频开头结尾自动缩放 | 开启后，游戏开始前是“适配画面”的大小，游戏开始时在 N 秒内收拢到配置的倍率，游戏结束后再放大回去；期间**圆环、轨迹、音频环的半径同步向外扩展，直到完全超出画面** |
| 视频开头结尾自动淡化 | 和自动缩放二选一（也可以都不开）。游戏开始前、结束后透明度为 0，刚开始/刚结束时在时长内线性变成正常透明度；对**主视频、圆环、轨迹、音频可视化**同时生效 |
| 自动缩放 / 淡化时长 | 上面这两段动画的时长（两者共用） |
| 启用裁切环 / 裁切半径 | 把原视频超出圆环的部分裁掉，圆心固定为输出画面中心。半径设得比视频小的值就能得到圆形画面（原来单独的“裁切设置”面板已并入这里） |

> **“适配画面”不是像素 1:1**，而是按原视频长宽比刚好放进画面：
> 例如 1920×1080 的输出，1620×1080（更窄）的视频用高度撑满、左右留空；
> 2414×1080（更宽，例如竖屏录制旋转 90° 后）的视频用宽度撑满、上下留空。
>
> **输出帧率不用手选**，由程序按原视频自动判断：
> * 固定帧率 → 输出固定帧率（每帧写一次，帧率规整）；
> * 可变帧率 → 输出可变帧率，且**每一帧的显示时间与原视频完全相同**
>   （每帧只编码一次，编码后直接改写 MP4 的逐帧时间表，见 7.3）。
>
> **解析视频期间**，「旋转原视频」和「HDR还原」页签里的控件会被临时禁用——这两项都会改变四角色块
> 的读取方式，解析中途改会让画面和角度对不上。点了 HDR 设置里的「确定」（以及切换「旋转原视频」）
> 之后重新解析的那段时间也算“解析中”，同样会禁用，解析结束才放开。

### 4.2 背景设置

背景固定是 **一层纯色底 + 可选的背景图或背景视频**（两者互斥，也可以都不选）：

| 配置 | 说明 |
| --- | --- |
| 纯色底颜色 | 只有 RGB，**不提供透明度**（最终视频是 MP4，没有透明通道）；默认黑色 |
| 启用背景图 | 勾选后把背景图叠在纯色底上面；没选图片时就只有纯色底 |
| 启用背景视频 | 把一段视频垫在画面最底下（例如手打画面）。和背景图互斥。背景视频**不做旋转矫正、不读角度、也不分析音频**，只读每一帧的时间；它和主视频一样**启动时不会自动加载上一次的**，选过之后才加载 |
| 背景透明度 | 0-255，只影响背景图 / 背景视频本身，不影响纯色底（两者共用） |
| 背景缩放方式 | 自动填满 / 水平填满 / 垂直填满 / 手动调整（手动时可改水平平移、竖直平移、缩放倍率）；图片和视频共用 |
| 视频偏移 | 背景视频相对主视频的偏移（秒）。默认 0 就是两个视频开头对齐；**正数表示背景视频向后偏移（晚出现）**，负数向前 |
| 对齐向导 | 弹窗里左边是主视频、右边是背景视频（都是未做任何处理的原始画面），各自拖动进度条或点「上一帧 / 下一帧」选到“应该是同一时刻”的两帧，点确定自动算出视频偏移（= 主视频时间 − 背景视频时间） |
| 背景视频音量 | 0-200%（默认 100%）。输出视频里背景视频的音量 |
| 时间线（输出时长和帧率）以哪个视频为准 | 「以主视频为准」：输出帧数、每帧时间就是主视频的，背景视频按「主视频时间 − 偏移」就近取帧；「以背景视频为准」：反过来，主视频按「背景视频时间 + 偏移」就近取帧。**超出另一个视频时间范围的帧就不显示那个视频**；以背景视频为准、背景又比主视频长时，超出主视频范围的那几帧只保留背景层，圆环、轨迹、音频可视化都不显示。切换后不需要重新解析主视频，只是重新做映射（旋转角度、音频频谱都按映射好的帧号取）；选了「以背景视频为准」又把背景改回图片 / 取消启用视频时，会自动回到以主视频为准。选的那个视频没加载时会按已加载的那个来 |

> 背景视频和主视频做时间线对齐时，**音频也一起对齐**：以主视频为准时背景音频晚「偏移」秒；
> 以背景视频为准时主视频音频晚「-偏移」秒；超出输出时段的部分会裁掉（见 7.7）。

### 4.3 圆环设置

画面中心的纯色装饰圆环。

| 配置 | 说明 |
| --- | --- |
| 启用 / 显示在视频上方 | 不勾选“上方”时画在视频下面（会被视频盖住，只在视频外围可见） |
| 半径 / 宽度 | 像素 |
| R/G/B/A | 颜色与透明度 |

### 4.4 轨迹设置

旋转轨迹：每一帧在 `起始半径 + 扩散速度 × (当前时间 - 该帧时间)` 的位置，按该帧的旋转角度放一个点，
所有点连起来就是向外扩散的轨迹。

| 配置 | 说明 |
| --- | --- |
| 起始半径 / 扩散速度 | 像素、像素/秒 |
| 最大半径 | 默认 2210。超出这个半径的轨迹点就不再显示（轨迹不会再画到画面外） |
| 线宽 | 轨迹线宽度（像素） |
| 颜色 | 含透明度 |

> 轨迹是**双线**的：除了按当前旋转角度绘制的那条，还会在“旋转角度 +180°”的位置画一条关于画面中心
> 对称的线。轨迹的旋转方向与视频校正后的旋转方向一致，拐角用二次贝塞尔平滑过。

### 4.5 音频可视化

可以配置任意多个环（点“添加一个音频环”，每个环都能单独删除）。

| 配置 | 说明 |
| --- | --- |
| 半径 | 环的基准圆半径（像素） |
| 高度 | 环的最大高度（像素）。**半径 + 高度** 就是外沿最大半径；**高度取负值表示向内生长** |
| 最低频率 / 最高频率 | 该环负责的频段（Hz），按对数分布映射到各个分段 |
| 频率分布方向 | 顺时针分布 / 逆时针分布，决定频率从低到高在环上铺开的方向 |
| 分段数 | 频谱分成多少段（2-720） |
| 起始角度 | 最低频率所在的角度 |
| 旋转速度 | 度/秒，负数表示反向旋转 |
| 线宽 / 柱宽 | 折线模式下是线宽，柱形模式下是柱子的宽度（柱宽完全由它决定） |
| 缓降时长 | 从满高度匀速落回 0 需要多少秒（内部换算成下落速度 1/秒）；**填 0 表示不缓降**，始终显示当前响度 |
| 音量增益 | 响度先按对数映射成高度百分比，再乘这个系数；**数值越大，同样的响度显示得越高**，算出来超过满高度就按满高度算（默认 1） |
| 显示类型 | 下拉框：**折线** / **柱形** |
| 颜色 | 含透明度 |

> * 各分段角度**均分 360° 且不重复**：例如分 36 段时第一段在 0°、最后一段在 350°，
>   不会有第 37 个点落回 360°。
> * **折线**模式把各段顶点连成首尾相接的折线（刻意不做曲线平滑，保留每个频段的尖角）；
>   **柱形**模式每段画一个矩形，宽度由“线宽/柱宽”决定、高度由响度决定。
> * 音频可视化固定绘制在 **背景之上、其它所有图层之下**。

### 4.6 HDR还原

HDR 视频（传输函数 PQ / HLG、10bit、bt2020）如果直接按 SDR 解释，整幅画面会被压到很暗，
四角色块的色值随之掉到 128 以下，取角度的阈值就判断不出来 —— 表现为**画面发暗 + 旋转矫正失效**。

面板最上面那行会直接给出结论：

| 状态 | 显示内容 |
| --- | --- |
| 识别到 HDR（已自动还原） | 「已自动还原：识别到 PQ（HDR10），已按视频内的元数据还原（内容峰值约 120 nit），下面的参数无需设置。」此时勾选框勾上但不可改，三个参数框与「确定」也禁用 |
| 没识别出 HDR | 「若画面明显偏暗、旋转矫正也没生效，可能是一段 HDR 视频：勾选下面这项并点「确定」试试。」 |
| 正在解析 / 还没加载视频 | 分别提示“稍后给出判断结果”“加载视频后会自动判断” |

| 配置 | 说明 |
| --- | --- |
| HDR 还原为 SDR | 手动开关。HDR 画面按 SDR 解释会整体压暗、四角色块跟着变暗读不出角度；勾选后按 PQ + bt2020 解释画面，改完点 **「确定」** 才会生效（会重新解析视频） |
| 峰值亮度 | 单位 nit，HDR 内容的最高亮度：**调小画面更亮**，调大更暗（默认 203） |
| 色调映射算法 | 直接映射 / Mobius / Reinhard / Hable，压缩高光的方式 |
| 去饱和强度 | 0~3，越大颜色越淡 |
| 确定 | 参数改完点它才真正应用并重新解析视频（避免边打字边解析） |

程序的处理方式：

| 情况 | 行为 |
| --- | --- |
| mp4 里能读出 HDR 类型（`color_transfer` 是 `smpte2084` / `arib-std-b67`） | 自动还原，勾选框显示为勾上并禁用。峰值亮度取 **MaxCLL**（内容实际最亮值），没有再退回母版最大亮度；这种“针对性还原”不做额外的高光压缩 |
| 读不出 HDR 类型（元数据缺失或写成 SDR） | 勾选框初始不勾选；用户勾选后按 PQ + bt2020 强行解释，并可用上面三个参数微调，点「确定」生效 |

滤镜用的是 ffmpeg 常见的那条链（`zscale` + `tonemap`）：

```
zscale(PQ/HLG → 线性, npl=峰值亮度) → 转 bt709 原色 → tonemap 压缩高光
→ 转回 bt709 + 8bit
```

几点实现细节：

* **峰值亮度（npl）决定整体亮度**。用母版最大亮度（比如 1000 nit）会整体偏暗，色块可能仍然低于阈值；
  用内容峰值（MaxCLL，常见 100~200）才对。实测同一个 HDR 视频：不做还原时只有 1.5% 的帧能读出角度，
  按 MaxCLL 还原后有 98% 的帧能正常读出。
* **HDR 还原必须排在裁角之前**（`readDegrees` 里滤镜的顺序是「HDR → 旋转 → 裁角」），
  这样读到的就是还原后的色块。
* 随包的 ffmpeg 如果没有 `zscale` / `tonemap` 滤镜（精简版常见），启动时会检测到并跳过还原，
  日志里会有一行 `hdr filters | zscale+tonemap=false`。

---

### 4.7 预览

左侧预览区的「预览」按钮在主视频加载完后可以点：填一个秒数，程序会从当前所在帧往后生成一小段
`preview.mp4`（固定写在当前文件夹里，每次直接覆盖），生成时可以点「中断输出」取消，
生成完会自动开窗口循环播放（带声音），关掉窗口就停止。

## 5. 图层顺序

```
背景（纯色底 + 可选背景图）
  └ 音频可视化（所有音频环）
      └ 圆环 / 轨迹（勾选“显示在视频下方”时）
          └ 原视频（旋转 + 缩放 + 透明度 + 圆形裁切）
              └ 圆环 / 轨迹（勾选“显示在视频上方”时）
```

---

## 6. 代码结构

| 文件 | 作用 |
| --- | --- |
| `startup.go` | 程序入口：启动失败时写 `启动失败.txt` 并弹提示 |
| `window.go` | 界面：六个配置面板、预览区、输出按钮、输出期间的界面锁定 |
| `config.go` | 所有配置结构、默认值、`config.json` 读写与校验 |
| `video.go` | 视频探测、并行解析（角度 / 时间戳 / 音频）、帧缓存、预览调度、顺序解码 |
| `render.go` | 图层合成：背景、视频旋转缩放裁切、圆环、轨迹、音频可视化 |
| `audio.go` | 音频解码、FFT 频谱分析、每帧每个分段的数值与缓降 |
| `timeline.go` | 时间线：主视频与背景视频的对齐映射（偏移、以谁为准）、就近取帧 |
| `bgvideo.go` | 背景视频：只读每帧时间；定点 / 顺序取帧（frameReader） |
| `output.go` | 编码：原始帧管道 + 音量 / 对齐后的混音、可中断、逐帧时间表、预览片段 |
| `mp4time.go` | 改写成品 MP4 的逐帧时间表（可变帧率精确还原） |
| `image_tool.go` | 图像类型转换、双线性插值、draw2d 矢量绘制辅助、角落色块解析 |
| `theme.go` | 界面主题：加载中文字体（含 `.ttc` 集合抽取） |
| `platform_windows.go` / `platform_darwin.go` / `platform_other.go` | 平台差异：隐藏控制台窗口、弹窗、字体目录 |
| `log.go` | 日志（UTF-8 带 BOM，记事本直接可读） |
| `tips.go` | 左下角的娱乐性提示 |
| `build.bat` / `build.ps1` | Windows：编译 + 打包 zip |
| `build.sh` | macOS：编译 + 组装 `.app` + 签名 + 打包 zip（支持 `--arch=both`） |
| `icon.png` / `icon.ico` / `icon.icns` | 程序图标：窗口/Dock 用 png、Windows exe 用 ico、macOS .app 用 icns |
| `app.rc` / `rsrc_windows_amd64.syso` | Windows 图标资源（`windres` 把 `app.rc` 编成 .syso，链接期嵌进 exe） |
| `使用说明.txt` / `使用说明-macOS.txt` | 随发布包发给最终用户的说明 |
| `编译说明-macOS.md` | macOS 编译、运行、依赖与排错 |
| `编译说明-流水线.md` | GitHub Actions 自动构建与发布说明（Windows + macOS 都在 GitHub 上打包） |
| `VERSION` | **软件版本号（唯一来源）**：两个打包脚本都从这里读，程序也会把它写进日志 |
| `.github/workflows/build-windows.yml` | GitHub Actions：编译 Windows 包（完整版 + 精简版） |
| `.github/workflows/build-macos.yml` | GitHub Actions：分别编译 macOS arm64 / x86_64 包（每个架构各出完整版 + 精简版） |
| `*_test.go` | 开发期测试（渲染出图、面板截图、短片段输出、界面构建、字体抽取） |

---

## 7. 关键实现

### 7.1 从四角色块反解旋转角度

录屏画面上，四个角各有一个纯色方块，编码成 12 个比特：

1. ffmpeg 用 `crop` 裁出四个 10×10 的区域，`hstack`/`vstack` 拼成一张 20×20 的小图，
   通过 `rawvideo` 管道读回来（每帧只有 1200 字节，开销极小）；
2. 每个角取 3 个采样点，对 RGB 做阈值化得到 24 位，其中 12 位有效；
3. 12 位拼成 0~4096 的整数，线性映射到 0~2π。

两个坑：滤镜输出必须显式 `-map "[corner]"`，否则 ffmpeg 会输出原始画面；
`-fps_mode passthrough` 保证读到的帧数和时间戳一一对应。

阈值判定用的是「RGB 是否大于 128」，所以**画面整体亮度直接决定能不能读出色块**：
HDR 视频按 SDR 解释后会整体压暗，色块掉到 128 以下就读不出来了（详见 4.6 的 HDR还原）。
裁角滤镜的顺序因此必须是「（自动转正）→ HDR 还原 → 手动旋转 → 裁角」。

> 自动转正由 ffmpeg 自己完成：不再传 `-noautorotate` 之后，视频自带的 Display Matrix
> 会在滤镜图之前生效，所以 `crop` 里的 `iw`/`ih` 就是转正后的尺寸，四个角自然是
> 「最终画面」的四个角。`probeVideo` 也按同一套规则把宽高换成转正后的值，
> 这样 `meta` 尺寸、`rawvideo` 每帧字节数、渲染尺寸三者始终一致。

### 7.2 视频合成

反向映射 + 双线性插值：对输出画面的每个像素算出它在原视频里的位置再去采样。
旋转 + 缩放是线性变换，逐像素只需要做加法，内层循环里没有三角函数；按行用全部 CPU 核心并行。
圆形裁切会先算出每行有效的横坐标范围，圆外的像素直接跳过。

矢量元素（圆环、轨迹、音频环）用 [`draw2d`](https://github.com/llgcode/draw2d) 的光栅器绘制，
边缘自带抗锯齿。注意 draw2d 的画笔按**预乘颜色**处理，半透明颜色要先做一次预乘，否则会发白。

### 7.3 逐帧时间与可变帧率

`ffmpeg -f rawvideo` 从管道读原始画面时，**所有帧都是等间隔的**，没法给单独一帧指定时间戳。
常见做法是重复写帧凑一个很细的固定帧率栅格，但那样每帧时间只能落在栅格刻度上，
长视频会累积成明显偏快/偏慢。这里的做法是：

1. 每一帧只编码一次；
2. 编码时加 `-bf 0`，让解码顺序等于显示顺序；
3. 编码完成后用 `mp4time.go` 解析成品 MP4，把视频轨的 `stts`（逐帧时长表）改写成原视频的帧时间；
   因为 `moov` 会变长，同时按差值平移 `stco` 里的块偏移；
4. 时间基固定 1/90000，与 MP4 源一致，改写后可以精确还原原值。

固定帧率视频不走这条路径（不加 `-bf 0`，时间表本来就是均匀的）。

> **容器里的预卷帧（edit list）**：剪辑/录屏软件导出的 MOV 常带 edit list——开头的几十帧、
> 有时末尾一帧被容器标成“不显示”（ffprobe 的 packet flags 里的 `D`）。ffmpeg 解码时不输出
> 这些帧，但 `nb_frames` 把它们算进去了。所以读时间戳时要跳过 `D` 帧、把 `FrameCount`
> 改成实际帧数，否则帧时间列表会比解码出来的帧多出一截，**每一帧都往后错位**：
> 实测某个 200 秒的 MOV 视频画面比声音慢了 0.43 秒（开头还从 0 一路涨到 0.43），
> 音频可视化也跟着错。`mp4time.go` 改写 `stts` 时会再按 `stsz` 的真实样本数截断一次兜底。

### 7.4 解析三路并行

* **角度**：走一遍 ffmpeg 的裁角滤镜，边读边追加；
* **时间戳**：用 `ffprobe -show_entries packet=pts_time,flags`（只读容器索引、不解码），
  跳过 `D`（不显示）的帧、排序后就是每帧的显示时间；数量对不上时退回逐帧解析；
* **音频**：先把整段音轨解码成单声道 16bit PCM（这一步不需要时间戳），
  再一边等时间戳一边逐帧做 4096 点 FFT，压缩成 256 个对数频带（20 Hz ~ 20 kHz），约 1KB/帧。

可预览帧数取三者的最小值，所以进度是均匀上涨的，不会出现“一直 0，最后突然 100%”。

### 7.5 预览缓存

预览是“按需定点解码”：每次拖动都用 `-ss` 起一个 ffmpeg 进程解码到目标帧。
最近渲染过的 12 帧会被缓存；任何配置改动都会清空缓存。
渲染完成时会再校验一次配置版本，版本变了就丢弃这张图并重新排一次重绘——
否则快速连续改参数时，先开始、后完成的那张“过时图像”会被写进缓存，新参数对应的画面永远不显示。

### 7.6 输出

渲染好的 RGBA 帧直接通过管道喂给 ffmpeg，没有中间文件。原视频音轨先完整提取成临时 m4a
（优先 `-c:a copy`，失败才重编码）再混流，保证**原声完整保留**；输出先写临时文件，
成功后才改名成目标文件，中断时删除，不会破坏已有文件。

输出时主视频、背景视频各开一个 `frameReader`（顺序解码、按帧号向前取）。时间线里的帧号
单调不减，所以两个视频都只需要顺序解一遍；同一帧被连续用到时直接复用缓冲。

### 7.7 时间线：背景视频怎么和主视频对齐

`timeline.go` 把两个视频对齐到同一条时间轴上（都以下标数组表示，解析完主视频后调用
`rebuildTimelineLocked`，之后改偏移 / 以谁为准 / 背景开关都只重算这个映射，**不会重新解析主视频**）：

| 数组 | 含义 |
| --- | --- |
| `tlTimes` | 输出每一帧的时间（“为准”视频的时间轴） |
| `tlMain` | 这一帧画主视频的哪一帧，-1 表示不画（超出主视频范围） |
| `tlBg` | 这一帧画背景视频的哪一帧，-1 表示不画 |
| `tlDegrees` | 这一帧的旋转角度（取 `tlMain` 对应的主视频角度） |

* 以主视频为准：`tlTimes = m.times`，`tlBg[k] = 背景视频里最接近 (tlTimes[k] − 偏移) 的那一帧`；
* 以背景视频为准：`tlTimes = 背景视频时间`，`tlMain[k] = 主视频里最接近 (tlTimes[k] + 偏移) 的一帧`；
* “最近一帧”用二分查找（`nearestFrameIndex`），目标时间超出 [0, 时长] 就是 -1（不画那个视频）；
* 旋转角度、音频可视化都按 `tlMain[k]` 去取主视频原来解析出来的 `degrees` / `audioValues`，
  所以切换时间线不需要重算角度或频谱；`renderState.mainIndex` 就是这个映射。

音频（`buildOutputAudio`）按同一套对齐关系处理：
以主视频为准时背景音频晚「偏移」秒（负偏移就是提前到 0 之前，用 `atrim` 裁掉开头）；
以背景视频为准时主视频音频晚「−偏移」秒。两路各自 `volume` 缩放（0~200%），
`amix=...:normalize=0` 只相加不衰减；只有主视频一路、音量 100%、整段输出时仍走
`-c:a copy` 直接复制原音轨（和以前完全一致）。音频可视化永远用主视频原始音量的频谱。

### 7.8 预览

左侧的「预览」按钮在主视频解析完成后可点：填一个秒数，就从当前帧往后生成一段
（不会超出结尾）完整视频，**固定写到程序当前目录的 preview.mp4，每次覆盖**。
它和正式输出走同一套 `runOutput`，只是范围限定在时间线的 `[from, to)` 帧，
进度用 `OutputInfo.Preview` 区分显示，可以点「中断输出」打断。
生成完直接**用系统默认播放器打开** preview.mp4（不弹自己的窗口，也不用 ffplay）。
从中间开始预览时，两个解码器都会 `-ss` 跳到要用到的第一帧再开始解，不会把前面的帧全解一遍。

---

## 8. 编译与打包

### 8.1 Windows

需要 Go 1.24+（PowerShell 5.1 及以上，Windows 自带）。

```bat
build.bat
```

一条命令做完：编译 → 复制 ffmpeg → 复制使用说明 → **打包成两个 zip**：

| 产物 | 内容 |
| --- | --- |
| `build\windows\Rotaeno视频编辑器\` | 开发时直接运行的目录（保留本机配置，带 ffmpeg） |
| `build\Rotaeno视频编辑器-windows-x64-v<版本>.zip` | **完整版**：带 `ffmpeg\` 目录（ffmpeg + ffprobe），开箱即用（约 127 MB） |
| `build\Rotaeno视频编辑器-windows-x64-v<版本>-noffmpeg.zip` | **精简版**：不带 ffmpeg 工具，只装程序（约 12 MB）；用户电脑上要自己准备好 ffmpeg / ffprobe |

zip 内结构（解压出来就是一个文件夹，双击里面的 exe 即可）：

```
Rotaeno视频编辑器\
    Rotaeno视频编辑器.exe      24 MB
    config.json                默认参数，不含任何本机路径
    使用说明.txt               面向普通用户的步骤与故障排查
    ffmpeg\ffmpeg.exe          141 MB   ← 只有完整版才有这个目录
    ffmpeg\ffprobe.exe         141 MB
```

> 两个包的内容只差 `ffmpeg\` 这个目录。**精简版**要求用户自己的电脑上能找到 ffmpeg
> （放到 exe 旁边的 `ffmpeg\` 目录、当前目录，或者 PATH 里都行，查找顺序见 8.5）。
>
> 发布包从一个临时目录“干净地”拼出来，不会带 `rotaeno_editer.log`、`启动失败.txt`、
> 本机视频路径。
>
> **exe 没有数字签名**：个人项目没有购买代码签名证书，所以用户第一次运行系统会提示
> “无法验证发布者 / 未知发布者”，macOS 上则会提示“无法验证开发者”。这是系统行为，
> 代码层面消不掉；`使用说明.txt` 的“情况 2”给了不吓人的操作办法
> （解压前右键压缩包 → 属性 → 解除锁定，之后就不再提示）。
> 要做到完全无提示，只能给 exe 做 Authenticode 签名（`.pfx` 证书 + `signtool` /
> `Set-AuthenticodeSignature`），需要时可以把签名步骤接进 `build.ps1` 和流水线。

```bat
build.bat -NoZip        REM 编译 + 复制 ffmpeg，但不打包（调试用）
build.bat -NoFfmpeg     REM 只编译 exe，不复制 ffmpeg（调试用，也不打包）
```

### 8.2 macOS

见 **[编译说明-macOS.md](编译说明-macOS.md)**。简单说：

```bash
chmod +x build.sh
./build.sh --arch=both     # 同时出 Apple 芯片(arm64) 和 Intel(x86_64) 两个包
```

需要 Xcode 命令行工具（`xcode-select --install`）+ Go 1.24+。产物：

```
build/macos-arm64/Rotaeno视频编辑器.app            开发时直接运行的 .app（带 ffmpeg）
build/Rotaeno视频编辑器-macOS-arm64-v<版本>.zip             完整版（带 ffmpeg / ffprobe）
build/Rotaeno视频编辑器-macOS-arm64-v<版本>-noffmpeg.zip    精简版（不带 ffmpeg 工具）
build/Rotaeno视频编辑器-macOS-x86_64-v<版本>.zip            完整版
build/Rotaeno视频编辑器-macOS-x86_64-v<版本>-noffmpeg.zip   精简版
```

精简版是把 `.app` 里的 `Contents/MacOS/ffmpeg/` 目录去掉后再打 zip 的（去掉文件后原有的 ad-hoc
签名会失效，脚本会重新签一次）。两种包的内容只差这个目录。

### 8.2.1 版本号写在哪儿

**只有一个地方：仓库根目录的 `VERSION` 文件**（一行，例如 `2.0.0`）。出包的脚本都从它读：

| 谁 | 怎么读 |
| --- | --- |
| `build.ps1`（Windows） | `$version = (Get-Content VERSION -Raw).Trim()`，进 zip 文件名 |
| `build.sh`（macOS） | `VERSION="$(tr -d '\r\n' < VERSION)"`，进 zip 文件名和 `Info.plist` |

两条 GitHub Actions 流水线只是调用这两个脚本，所以也间接用的是同一份版本号。
程序本身也 `//go:embed VERSION`，启动时把版本号写进日志（`version: 2.0.0`），
这样拿到用户的日志就能确认他装的是哪个版本。`TestVersionSingleSource` 会检查
这两处没有自己写死版本号。

### 8.3 自动构建（CI）

**两个平台都在 GitHub Actions 上打包**（原来的 Gitee Go 流水线已删除，`.workflow/` 目录不再存在）：

| 平台 | 在哪构建 | 配置文件 | 产物 |
| --- | --- | --- | --- |
| Windows | GitHub Actions `windows-latest`（原生编译，机器自带的 mingw gcc） | `.github/workflows/build-windows.yml` | 完整版 + 精简版 2 个 zip |
| macOS ×2 | GitHub Actions `macos-latest`（`build.sh --arch=both`） | `.github/workflows/build-macos.yml` | arm64 / x86_64 各 2 个 zip，共 4 个 |

另有手机端（Android / iOS）的流水线，见 8.6。

推送到 `master` 自动触发，也可以在网页上手动点 “Run workflow”。具体步骤与下载产物见
**[编译说明-流水线.md](编译说明-流水线.md)**。

> **Windows 也能在 GitHub 上打包**：GitHub 的 `windows-latest` 是真正的 Windows 虚拟机
> （Windows Server，装了 Go、PowerShell、MinGW-w64 的 gcc 和 7-Zip），Fyne 的 Windows 端
> 直接用 cgo + gcc 编译即可，`build.ps1` 原样能跑，不需要像 Gitee Go 那样在 Linux 上交叉编译。
> 唯一要注意的是 GitHub 对**单个文件 100 MB** 的硬限制：仓库里 `windows\ffmpeg\*.exe`
> 每个约 141 MB，普通 git 推不上去，所以 Windows 流水线里有一个兜底步骤——
> checkout 里缺这三个工具时，当场下载 gyan.dev 的 ffmpeg release full（项目自带的就是这个
> 来源的完整版）并用 7z 解开。macOS 的 ffmpeg 二进制都小于 100 MB，不受影响。

### 8.4 构建方式的三个注意点

* **必须用 `go build .`（编译整个包）**，不能把 `.go` 文件一个个列在命令行上——
  逐个列文件时 Go 会忽略 `//go:build` 约束，三个 `platform_*.go` 里的同名函数会冲突。
* **`build.ps1` 必须保存成 UTF-8 带 BOM**：Windows PowerShell 5.1 会按系统 ANSI 代码页
  解析脚本，BOM 丢了中文路径就成乱码。脚本开头有编码自检，会直接提示。
  `build.bat` 则相反，必须是**纯 ASCII**：cmd.exe 在 `chcp 65001` 下解析批处理会丢字节，
  只要 .bat 里出现中文，后面的命令就会被拆碎执行。
* **换图标要重新生成 `rsrc_windows_amd64.syso`**。图标分三层，改的时候一起换：
  1. 窗口/Dock 图标：`icon.png`（`//go:embed` 进程序，`startup.go` 里 `a.SetIcon`）；
  2. Windows exe 文件图标：`icon.ico` → `app.rc` → `rsrc_windows_amd64.syso`
     （`.syso` 会被 `go build` 自动链接，GitHub 的 Windows 构建机上也一样生效）。
     换 `icon.ico` 后执行：
     ```bat
     windres --target=pe-x86-64 -O coff -i app.rc -o rsrc_windows_amd64.syso
     ```
     （`windres` 随 mingw 提供；GitHub 的 Windows 构建机自带 mingw 也带）
  3. macOS `.app` 图标：`icon.icns`，`build.sh` 会把它复制成
     `Contents/Resources/AppIcon.icns` 并写进 `Info.plist`。

### 8.5 关于 ffmpeg

程序需要完整版 ffmpeg。仓库里按平台/架构各放了一份（带 ffmpeg、ffprobe 两个工具）：

| 目录 | 用途 |
| --- | --- |
| `windows\ffmpeg\` | Windows 完整版发布包 |
| `darwin\x86_64\ffmpeg\` | macOS Intel 包（`--arch=x86_64`） |
| `darwin\arm64\ffmpeg\` | macOS Apple 芯片包（`--arch=arm64`） |

`build.sh` 打包时按目标架构自动从对应的目录取，**两个 mac 包里带的是各自架构的原生 ffmpeg**，
Apple 芯片用户不再需要装 Rosetta。

精简版（`-noffmpeg`）没有 ffmpeg 工具，得用户自己的电脑上能找到它们
（运行时查找顺序：`<exe 目录>/ffmpeg/` → `<当前目录>/ffmpeg/` → 当前目录下的平台目录 → 系统 `PATH`）。
预览生成完是用**系统默认播放器**打开的，所以包里不需要 ffplay（仓库的 ffmpeg 目录里虽然还留着
ffplay 文件，打包时不再复制）。

它必须支持：

* 滤镜 `crop`、`hstack`、`vstack`（解析四角色块）、`zscale` + `tonemap`（HDR 还原）
* 输入/输出 `rawvideo`、`image2pipe`、`s16le`
* 编码器 `libx264`、`aac`

运行时查找顺序：`<exe 目录>/ffmpeg/` → `<当前目录>/ffmpeg/` → `<当前目录>/windows|darwin/<架构>/ffmpeg/` → 系统 `PATH`。
`build.ps1` / `build.sh` 复制完会打印 ffmpeg 版本和架构，架构和程序不一致时会警告。


### 8.6 手机端（Android / iOS）

`.github/workflows/build-android.yml` 和 `build-ios.yml` 会在 GitHub Actions 上打手机包
（推 `master` 自动跑，也能手动 Run workflow）：

| 平台 | 在哪构建 | 产物 |
| --- | --- | --- |
| Android（arm64-v8a） | `ubuntu-latest`（镜像自带 Android SDK 和 NDK），`fyne package -os android/arm64` | `build/android/RotaenoVideoEditor-Android-v<版本>.apk`（Fyne 会用调试签名签好，可直接侧载） |
| iOS（arm64） | `macos-latest`（自带 Xcode），`GOOS=ios GOARCH=arm64` 交叉编译后手工组 `.app` | `build/RotaenoVideoEditor-iOS-arm64-v<版本>-unsigned.zip`：**未签名**，装真机 / 上架要 Apple 开发者证书再签（`fyne package -os ios` 本身就要证书） |

Android 用 `fyne.io/tools@v1.7.5` 的 `fyne` 工具打包；Fyne 依赖用 `v2.6.2`（v2.6.1 在 Android 上输入框按退格会一次删两个字符，v2.6.2 已修）。仓库里的手机端 ffmpeg 静态库只有 arm64 一份，
所以只打成 `android/arm64`（不再带 armeabi-v7a 等其它 ABI）。iOS 的编译环境变量照 Fyne 打包工具的做法：
`CC` 用 `xcrun --sdk iphoneos --find clang`，`CGO_CFLAGS` / `CGO_LDFLAGS` 是在「解出 iOS 版 ffmpeg 静态库」
写进去的 `-I…/include`、`-L…/lib -lav…` 后面**追加** `-isysroot <iphoneos sdk> -miphoneos-version-min=14.0 -arch arm64`
（直接赋值会把 include / 链接参数覆盖掉）。
`Info.plist` 是 workflow 里按 Fyne 的模板简化后写的（去掉了需要 storyboard 的 `UILaunchStoryboardName`，改用 `UILaunchScreen`）。

代码上为手机做的适配：

* 新增 `platform_mobile.go`（`//go:build android || ios`）：手机版的 `hideCommandWindow`、`showMessageBox`、
  系统字体目录和中文字体候选（Android 的 NotoSansCJK、iOS 的苹方）。
* `platform_darwin.go` 的构建约束改成 `darwin && !ios` —— `GOOS=ios` 同时满足 `darwin` 约束，
  不改会和 `platform_mobile.go` 重复定义；`platform_other.go` 也排除 `android` / `ios`。
* `defaultConfigPath()`：Android 用 Fyne 的 Android 驱动设好的 `FILESDIR`（应用私有文件目录，
  Android 上拿不到可用的 HOME）；iOS 走 `os.UserConfigDir()`（就是 `~/Library/Application Support`）。
* `checkTools()`：手机端不再检查 ffmpeg / ffprobe 可执行文件（它们根本不存在），直接返回成功。

手机端的媒体处理由 `mobile_media.go`（`//go:build android || ios`）用 cgo 在进程内调静态库完成，
桌面的 `os/exec` 调 ffmpeg / ffprobe 的代码保留不动（入口处按 `mobileMedia` 分流）：

* **探测 / 时间戳**：`r_probe` 读宽高、帧率、`nb_frames`、时长、显示的旋转矩阵、HDR 传输函数和 MaxCLL；
  `r_packet_times` 读 packet 的 pts 和 `AV_PKT_FLAG_DISCARD`（对应桌面的「D 帧」）；数量对不上时
  `r_frame_times` 逐帧解码兜底。
* **解码取帧**：`RReader` 用 `avformat` + `avcodec` + `swscale` 解码成 RGBA，`av_seek_frame(BACKWARD)` 后
  丢掉目标时间之前的帧（对应 `-ss`）；HDR 还原走 libavfilter 的 `zscale` + `tonemap` 滤镜图。
  旋转（显示矩阵 + 手动旋转）由 `rotateRGBA` 在 Go 里做；读角度时取四角 10×10 色块拼成 20×20 交给
  `getDegreeFromBuffer`，和桌面版滤镜的语义一致。
* **音频**：`r_decode_audio` 用 `swresample` 解成 44.1kHz s16le（可视化用单声道，混音用立体声）；
  桌面 `buildOutputAudio` 的 `atrim` / `adelay` / `volume` / `amix` 改成 Go 里按采样对齐、缩放、相加，
  写出 WAV 再喂给编码器。
* **编码**：`REncoder` → MP4。Android 用 `libx264`（preset medium、crf 20），iOS 用系统的
  `h264_videotoolbox`（硬编）；`max_b_frames=0`、gop 250、`movflags=+faststart`、
  `video_track_timescale=90000`；音频轨 AAC（1024 采样一帧）随视频帧交错写入；变帧率的 stts 仍由
  `mp4time.go` 在编码完成后改写。
* **文件选择 / 保存**：Android 的选择器返回 `content://` 时，`pickedFilePath` 先把内容拷到临时文件；
  保存时先输出到临时文件，完成后通过 Fyne 的写入流写回（`pendingWriter`）。手机端「预览」没有
  `open` / `start` 可调，只弹窗显示生成的预览文件路径；预览文件在手机端写到应用临时目录（不写工作目录）。
  手机端输出前会先用程序自己的对话框确认最终文件名，保存后如果系统文件管理器把文件起成了别的名字，
  会用 Android 的 `DocumentsContract.renameDocument` 改回用户填写的名字（缺 `.mp4` 也会自动补上），
  改完后再查一次实际显示名，避免文件已经正确却误报失败；
  配置在每次参数改动后立即保存，不依赖应用关闭回调（手机端被划掉进程时也能保留）。

> **手机端 ffmpeg 静态库**：两个 zip 放在仓库的 `mobile/ffmpeg/` 下
> （`ffmpeg-android-arm64.zip` / `ffmpeg-ios-arm64.zip`，里面是含 `include/` + `lib/*.a` 的 tar.gz）。
> 仓库里现在的 zip 已含 zimg：解出来有 `lib/libzimg.a` 和 `include/zimg.h`，Android / iOS workflow 会检查它。
> 从 GitHub Actions 下载 artifact 时最外层还会再套一个 zip，解一层后拿到的 `ffmpeg-*-arm64.zip` 才是要放进
> `mobile/ffmpeg/` 的文件（构建脚本也兼容把外层 zip 直接放进去）。
> 来源：ffmpeg 7.1 源码（<https://ffmpeg.org/releases/ffmpeg-7.1.tar.xz>）、
> x264（Android，libx264 软编码，<https://code.videolan.org/videolan/x264.git>）、
> zimg（HDR 还原的 zscale 依赖，<https://github.com/sekrit-twc/zimg.git>，要带 graphengine 子模块），
> 在 GitHub Actions 上用 NDK / Xcode 编出来；iOS 那份用系统的 `h264_videotoolbox` 硬件编码器、不带 x264，
> 并且 `--disable-avdevice --disable-audiotoolbox --disable-metal`（少链系统框架）。
> Android / iOS 的构建 workflow 会先把它们解到 `mobile/ffmpeg/android|ios/` 再设 `CGO_CFLAGS` / `CGO_LDFLAGS`
> （Android 带 `-lpostproc -lzimg -lz -lm -ldl -lc++_static -lc++abi`（C++ 运行时静态链接，APK 不需要 libc++_shared.so）和
> `-Wl,-z,max-page-size=16384`；iOS 带 `-lzimg -lz -lbz2 -liconv -lc++` 和 VideoToolbox /
> CoreMedia / CoreVideo / CoreFoundation / AudioToolbox 框架）。
>
> 静态库已经编好并随仓库提供，Android / iOS 构建直接解压使用，**不再有单独的编库流水线**；
> 以后要换库，直接把新的同名 zip 放到 `mobile/ffmpeg/` 即可。
>
> **已知限制**：iOS 包仍未签名（装真机 / 上架要 Apple 开发者账号再签）；手机端预览只弹路径；
> 手机端导出是普通的前台任务，**导出期间要保持 App 在前台**（程序会自动保持屏幕常亮，但切到其它应用后
> Android 仍可能回收后台进程，表现为没有崩溃日志的“闪退”）；手机端音频混音、HDR 效果、编码参数还没有
> 在真机上充分实测；Linux 桌面仍走 ffmpeg 命令行。

---

## 9. 测试

**仓库里不带任何视频素材**，所以测试全部是“不需要视频”的：界面构建、配置迁移、
HDR 滤镜字符串、字体抽取、CI 配置校验，以及渲染一帧没有视频时的画面。

```bash
go test ./...                              # 全部（约 3 秒）
go test -run TestBuildUI -v                # 无头验证界面能构建、增删音频环、锁定解禁
go test -run TestCapturePanels -v          # 用软件渲染器把各配置面板画成 png，检查排版
go test -run TestRenderNoVideo -v          # 未加载视频时也要能画出背景和圆环
go test -run TestBuildHDRFilter -v         # HDR 还原的 ffmpeg 滤镜字符串
go test -run TestHDRStatusText -v          # "HDR还原"页签顶部的说明文字
go test -run TestExtractTTFFace -v         # .ttc 字体集合抽取
go test -run TestVersionSingleSource -v    # 版本号只写在 VERSION 文件里
```

> 以前有依赖 `Stargazer.mp4` / `enginStart.mp4` 的渲染、输出、可变帧率测试。
> 那些素材有好几百 MB、没法随仓库分发，缺文件时只能 skip，收益不大，已经从仓库移除。
> 需要验证输出链路时，手动拿一段录屏在界面里跑一次即可。
> 测试的临时文件都写到 `ROTAENO_TEST_OUT`（默认系统临时目录）。

---

## 10. 已知限制

* 旋转角度依赖画面四角的纯色色块，录制时必须开启游戏的“直播模式”；没有色块的视频角度会一直是 0，
  只能当普通视频处理。
* 预览是“按需定点解码”的：GOP 较长的视频上单帧预览会有 0.2~0.5 秒延迟，属正常现象。
* 输出是按顺序整体重新解码 + 渲染 + 编码的，1080p60 的视频大致需要几分钟。
* 只有 H.264 软件编码（libx264 / CRF 20 / preset medium），暂不支持自定义码率与硬件编码。
* **视频自带旋转标记（Display Matrix / `rotate` tag）时按标记自动转正**：手机录横屏常是
  “竖着存 + 一个 90° 标记”，解码时 ffmpeg 会先按标记把画面转过来，程序解析出的宽高也是转正后的尺寸。
  用户再选「旋转原视频」就是在这基础上叠加，四角色块始终从“最终画面”里读。

---

## 11. 排错

先看左下角的提示和日志 `rotaeno_editer.log`（UTF-8，记事本可直接打开）。

**Q：选完视频后预览框一直黑的？**

1. 启动时会检查 ffmpeg，弹窗提示 ffmpeg 不可用时，说明 exe 旁边缺少 `ffmpeg\` 目录；
2. ffmpeg 是精简版（缺 `crop`/`hstack`）时，四角色块解析会失败、画面也不会旋转，换成完整版即可。

**Q：程序启动时弹窗说“无法运行 ffmpeg”？**
把完整的 `ffmpeg`、`ffprobe` 放进可执行文件同级的 `ffmpeg` 目录。
启动时程序会把实际使用的 ffmpeg 路径和版本写进日志，可以先看日志确认。

* **Windows**：确认 `ffmpeg\` 里是 `ffmpeg.exe`、`ffprobe.exe`。
* **macOS**：包里的 ffmpeg 是**按架构各带一份**的（`--arch=arm64` 的包带 arm64 版）。
  如果仍然报这个错，多半是：
  1. 用第三方解压工具解压丢了执行权限 —— 终端执行
     `chmod +x "/Applications/Rotaeno视频编辑器.app/Contents/MacOS/ffmpeg/"*`；
  2. 包被换过/被人动过 —— 重新解压一份发布包；
  3. 用的是**旧版本**的 arm64 包（那时候包里带的是 Intel 版 ffmpeg），需要 Rosetta 2：
     `softwareupdate --install-rosetta --agree-to-license`，或换成新版发布包。

**Q：界面上的中文全是方块？**
没找到中文字体。把任意中文 `.ttf` 改名为 `font.ttf` 放到可执行文件旁边（优先生效），
或在系统里安装中文语言包。日志里会有一行“界面字体使用 …”说明当前用的是哪个文件。

**Q：双击没反应 / 一闪而过？**
绝大多数是显卡驱动问题（没有 OpenGL 2.1）：更新驱动、不要用远程桌面、虚拟机开 3D 加速。
启动失败时会生成 `启动失败.txt`，拿来就能定位。

**Q：Windows 弹「已保护你的电脑」？**
exe 没有数字签名，点「更多信息 → 仍要运行」即可。

**Q：`build.bat` 报 `'wsgui' 不是内部或外部命令`？**
`build.bat` 里混进了中文（或 BOM）。它必须保持纯 ASCII，中文只允许出现在 `build.ps1` 里。

**Q：改了 `build.ps1` 后中文路径变乱码？**
保存时丢了 UTF-8 BOM，用编辑器的「UTF-8 with BOM」另存。

**Q：发布包为什么这么大？**
完整版压缩后约 127 MB，主要是 ffmpeg / ffprobe 两个可执行文件（每个约 141 MB）；
ffmpeg 本身已经是压缩过的二进制，再压不下去。不想带这两个工具的话可以用
`-noffmpeg` 的精简版（约 12 MB），但它要求用户电脑上自己准备好完整版 ffmpeg（含
`crop`/`hstack`/`vstack`/`zscale`/`libx264` 这些能力），否则会解析失败。

**Q：HDR 视频打开后画面很暗、旋转也不对？**
见 4.6 的「HDR还原」页签。简单说：HDR（PQ/HLG）画面直接按 SDR 解释会整体压暗，
四角色块也随之变暗、读不出角度。程序能识别出 HDR 类型时会自动按元数据转换（页签里会写“已自动还原”）；
识别不到时勾选「HDR 还原为 SDR」并点「确定」手动转换。
