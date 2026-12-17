# 第三方组件

控制台采用 [shadcn/ui dashboard-01](https://ui.shadcn.com/blocks?category=dashboard) 的侧栏、图表和表格结构。通用组件基于 [New York v4 组件](https://github.com/shadcn-ui/ui/tree/6261bd89f72d794aea491482cc2acfd8dc3d63e2/apps/v4/registry/new-york-v4/ui)，参考的 [dashboard-01 源码](https://github.com/shadcn-ui/ui/tree/6261bd89f72d794aea491482cc2acfd8dc3d63e2/apps/v4/registry/new-york-v4/blocks/dashboard-01) 固定于同一修订。组件移植为 Vite SPA，应用布局、路由和数据改为 RunIsle 控制面。原组件 MIT 许可见 [LICENSE.shadcn.md](LICENSE.shadcn.md)。

Guest 终端使用 `@xterm/xterm` 6.0.0 和 `@xterm/addon-fit` 0.11.0。两者的 MIT 许可随源码和容器镜像分发。 [xterm.js 许可](LICENSE.xterm.txt) · [Fit Addon 许可](LICENSE.xterm-addon-fit.txt) · [官方 API](https://xtermjs.org/docs/api/terminal/classes/terminal/)

## shadcn-admin 与本地字体

当前资源管理台移植 [satnaing/shadcn-admin](https://github.com/satnaing/shadcn-admin/tree/de00d9aecf83d50a2aba9770fdf25c4811b39281) 的主题、布局、导航、搜索、外观配置、认证、仪表板、表格、设置页和 UI 组件，适配 RunIsle 权限、React Router、数据接口和双语。上游修订为 `de00d9aecf83d50a2aba9770fdf25c4811b39281`。Copyright (c) 2024 Sat Naing，见 [MIT 许可](LICENSE.shadcn-admin.txt)。

Inter 和 Manrope 拉丁可变字体来自本地 `@fontsource-variable/inter` 和 `@fontsource-variable/manrope` 5.3.2，随 CSS 内联分发。见 [Inter SIL OFL 1.1](LICENSE.inter.txt) 和 [Manrope SIL OFL 1.1](LICENSE.manrope.txt)。以上许可全文可在管理台「外观设置 → 第三方许可」展开阅读。
