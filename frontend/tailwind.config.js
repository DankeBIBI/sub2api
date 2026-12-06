/** @type {import('tailwindcss').Config} */
export default {
  content: ['./index.html', './src/**/*.{vue,js,ts,jsx,tsx}'],
  darkMode: 'class',
  theme: {
    extend: {
      colors: {
        // ============================================================
        // Material Design 3 — Baseline 紫色调色板 (Tonal Palette)
        // 来源: https://m3.material.io/styles/color/the-color-system/tokens
        //
        // M3 关键角色映射:
        //   亮色 primary        = 500 (#6750A4, tone 30)
        //   亮色 on-primary     = white
        //   亮色 primary-container    = 100 (#EADDFF, tone 80)
        //   亮色 on-primary-container  = 900 (#21005D, tone 10)
        //   暗色 primary        = 400 (#D0BCFF, tone 70)
        //   暗色 on-primary     = 800 (#381E72)
        //   暗色 primary-container    = 700 (#4F378B, tone 20)
        //
        // 阶梯设计意图:
        //   50-100  = 容器底色(primary-container 家族), 亮色下作浅色选中态
        //   200-400 = 暗色模式下的前景强调色(暗底需要亮紫)
        //   500-700 = 亮色模式实心按钮 / 强调文字
        //   800-950 = 反白文字 / on-primary-container / 暗底容器叠加
        // ============================================================
        primary: {
          50: '#f6edff', // tone 90  - 亮色 subtle 选中底
          100: '#eaddff', // tone 80  - primary-container (亮)
          200: '#e3d9ff', // tone 75  - 浅紫(边界)
          300: '#d8c7ff', // tone 65  - 浅紫
          400: '#d0bcff', // tone 70  - 暗色模式 primary
          500: '#6750a4', // tone 30  - 亮色模式 primary
          600: '#4f378b', // tone 20  - primary-container (暗) / hover
          700: '#3a1d6e', // tone 15  - 暗底容器叠加
          800: '#381e72', // tone 20  - 暗色 on-primary
          900: '#21005d', // tone 10  - on-primary-container (亮)
          950: '#15004a'
        },
        // M3 亮色中性调色板 (Neutral Tonal Palette)
        // 50-300 = surface-container 家族, 400-600 = outline / on-surface-variant
        accent: {
          50: '#fdfbfd',
          100: '#f7f2fa', // surface-container-low
          200: '#ece6f0', // surface-container-high
          300: '#e6e0e9', // surface-container-highest
          400: '#cac4d0', // outline-variant
          500: '#79747e', // outline
          600: '#49454f', // on-surface-variant
          700: '#36343b', // surface-container-highest (暗)
          800: '#211f26', // surface-container (暗)
          900: '#1d1b20', // surface-container-low (暗)
          950: '#141218' // surface (暗)
        },
        // ============================================================
        // M3 暗色模式 surface 层级 + 文字/描边角色
        //
        // ⚠️ 使用规则:数字越大 = 颜色越深(与 Tailwind 常规直觉一致)
        //    50       = on-surface(主文字,最亮)      #E6E0E9
        //    100-400  = on-surface-variant / outline 家族(次要文字与描边)
        //    500-600  = outline / outline-variant(描边)
        //    700      = surface-container-highest(hover / 软描边)
        //    800      = surface-container-high(卡片 / 输入框)
        //    900      = surface-container-low(页面背景)
        //    950      = surface(最深底色)
        // 本阶梯刻意保持与改造前一致的数值语义,避免影响 300+ 存量调用点。
        // ============================================================
        dark: {
          50: '#e6e0e9', // on-surface(主文字,最亮)
          100: '#cac4d0', // on-surface-variant(次要文字)
          200: '#938f99', // outline(强描边)
          300: '#79747e', // outline 过渡
          400: '#cac4d0', // on-surface-variant(次要文字)
          500: '#938f99', // outline(次要描边 / 弱图标)
          600: '#49454f', // outline-variant(常规描边)
          700: '#36343b', // surface-container-highest(hover / 软描边)
          800: '#2b2930', // surface-container-high(卡片 / 输入框)
          900: '#1d1b20', // surface-container-low(页面背景)
          950: '#141218' // surface(最深底色)
        },
        // M3 语义角色(直接按官方 token 名暴露,供新组件引用)
        // ============================================================
        // 覆盖 Tailwind 内置 gray 阶梯 → M3 亮色 Neutral 调色板
        // 全站亮色模式大量使用 bg-gray-50 / text-gray-900 / border-gray-200,
        // 覆盖后无需改动任何组件即可获得 M3 亮色 surface 层级。
        //   50  = surface              (#FEF7FF, M3 最外层背景)
        //   100 = surface-container-low
        //   200 = surface-container     (普通卡片 / 常规描边)
        //   300 = surface-container-high(输入框 / 顶栏)
        //   400 = neutral-40           (hover 描边 / 次要图标)
        //   500 = outline              (#79747E, M3 outline)
        //   600 = on-surface-variant   (#49454F, 次要文字)
        //   700 = on-surface           (#1D1B20, 主文字)
        //   800/900/950 = 更深层级
        // ============================================================
        gray: {
          50: '#fef7ff', // M3 surface
          100: '#f7f2fa', // surface-container-low
          200: '#ece6f0', // surface-container
          300: '#e6e0e9', // surface-container-high
          400: '#938f99', // neutral-40(hover 描边 / 图标)
          500: '#79747e', // outline
          600: '#49454f', // on-surface-variant
          700: '#1d1b20', // on-surface
          800: '#1d1b20',
          900: '#141218', // surface (暗色兜底)
          950: '#0b0910'
        },
        m3: {
          primary: '#6750a4',
          'on-primary': '#ffffff',
          'primary-container': '#eaddff',
          'on-primary-container': '#21005d',
          secondary: '#625b71',
          'on-secondary': '#ffffff',
          'secondary-container': '#e8def8',
          'on-secondary-container': '#1d192b',
          tertiary: '#7d5260',
          'on-tertiary': '#ffffff',
          'tertiary-container': '#ffd8e4',
          'on-tertiary-container': '#31111d',
          error: '#b3261e',
          'on-error': '#ffffff',
          'error-container': '#f9dedc',
          'on-error-container': '#410e0b',
          surface: '#fef7ff',
          'on-surface': '#1d1b20',
          'on-surface-variant': '#49454f',
          outline: '#79747e',
          'outline-variant': '#cac4d0',
          inverse: '#313033',
          'inverse-surface': '#e6e0e9'
        }
      },
      fontFamily: {
        sans: [
          'system-ui',
          '-apple-system',
          'BlinkMacSystemFont',
          'Segoe UI',
          'Roboto',
          'Helvetica Neue',
          'Arial',
          'PingFang SC',
          'Hiragino Sans GB',
          'Microsoft YaHei',
          'sans-serif'
        ],
        mono: ['ui-monospace', 'SFMono-Regular', 'Menlo', 'Monaco', 'Consolas', 'monospace']
      },
      // ============================================================
      // M3 Elevation —— 官方 5 级 elevation 体系
      // level 0 = 无阴影; 1 = 卡片浮起; 2 = 菜单/悬浮; 3 = Dialog; 4/5 = FAB
      // 保留 glass / glow / inner-glow 历史 key 名,避免 68 个文件的调用点失效,
      // 但其取值已改为 M3 风格的低透明度、大扩散、弱色相阴影。
      // ============================================================
      boxShadow: {
        // M3 elevation 1 —— 常规卡片静置态
        card: '0 1px 2px 0 rgb(0 0 0 / 0.30), 0 1px 3px 1px rgb(0 0 0 / 0.15)',
        // M3 elevation 2 —— 卡片 hover(浮起 + 主色投影)
        'card-hover': '0 1px 2px 0 rgb(0 0 0 / 0.30), 0 2px 6px 2px rgb(0 0 0 / 0.15)',
        // M3 elevation 2 —— 菜单 / 下拉
        'glass-sm': '0 1px 2px 0 rgb(0 0 0 / 0.30), 0 2px 6px 2px rgb(0 0 0 / 0.15)',
        // M3 elevation 3 —— Dialog / Modal
        glass: '0 1px 3px 0 rgb(0 0 0 / 0.30), 0 4px 8px 3px rgb(0 0 0 / 0.15)',
        // M3 elevation 4 —— FAB / 重要浮层(主色投影)
        glow: '0 2px 3px 0 rgb(0 0 0 / 0.30), 0 6px 10px 4px rgb(0 0 0 / 0.15)',
        'glow-lg': '0 4px 5px 0 rgb(0 0 0 / 0.30), 0 8px 12px 6px rgb(0 0 0 / 0.15)',
        // 历史 key:顶栏/吸顶元素,弱化投影贴合 M3 surface 扁平化
        'inner-glow': 'inset 0 1px 0 rgb(255 255 255 / 0.05)'
      },
      // ============================================================
      // M3 不使用彩色渐变作为主视觉(禁止项)。
      // 保留以下 key 名仅为兼容 68 个文件的历史调用点,取值改为
      // 「单一主色的极弱晕染」,视觉上等价于 M3 的 surface tint,
      // 既不会呈现彩虹渐变,也不会让调用方编译失败。
      // ============================================================
      backgroundImage: {
        'gradient-radial': 'radial-gradient(var(--tw-gradient-stops))',
        // M3 surface tint:主色 4% 晕染,替代原 135° 彩色渐变
        'gradient-primary': 'linear-gradient(135deg, #f6edff 0%, #eaddff 100%)',
        'gradient-dark': 'linear-gradient(135deg, #1d1b20 0%, #141218 100%)',
        'gradient-glass': 'linear-gradient(135deg, rgba(255,255,255,0.72) 0%, rgba(247,242,250,0.72) 100%)',
        // 原 mesh 三色 radial 光斑(M3 禁止)→ 改为单一主色极弱晕染,保留装饰层功能
        'mesh-gradient':
          'radial-gradient(at 40% 20%, rgba(103, 80, 164, 0.04) 0px, transparent 50%), radial-gradient(at 80% 0%, rgba(103, 80, 164, 0.03) 0px, transparent 50%), radial-gradient(at 0% 50%, rgba(103, 80, 164, 0.03) 0px, transparent 50%)'
      },
      // ============================================================
      // M3 圆角 —— Shape Scale
      // 保留 Tailwind 默认阶梯名(避免破坏既有 rounded-* 调用),
      // 另加 M3 语义 key(xs/sm/md/lg/xl/full)供新组件使用。
      // ============================================================
      borderRadius: {
        '4xl': '2rem',
        // M3 shape scale
        'm3-xs': '4px', // checkbox / 小角标
        'm3-sm': '8px', // chip / switch track 辅助
        'm3-md': '12px', // 菜单 / 输入框(Filled Text Field)
        'm3-lg': '16px', // FAB / 卡片(Card / FAB)
        'm3-xl': '28px', // Dialog / Bottom Sheet
        'm3-full': '9999px' // 按钮 / 胶囊
      },
      animation: {
        'fade-in': 'fadeIn 0.3s ease-out',
        'slide-up': 'slideUp 0.3s ease-out',
        'slide-down': 'slideDown 0.3s ease-out',
        'slide-in-right': 'slideInRight 0.3s ease-out',
        'scale-in': 'scaleIn 0.2s ease-out',
        'pulse-slow': 'pulse 3s cubic-bezier(0.4, 0, 0.6, 1) infinite',
        shimmer: 'shimmer 2s linear infinite',
        glow: 'glow 2s ease-in-out infinite alternate'
      },
      keyframes: {
        fadeIn: {
          '0%': { opacity: '0' },
          '100%': { opacity: '1' }
        },
        slideUp: {
          '0%': { opacity: '0', transform: 'translateY(10px)' },
          '100%': { opacity: '1', transform: 'translateY(0)' }
        },
        slideDown: {
          '0%': { opacity: '0', transform: 'translateY(-10px)' },
          '100%': { opacity: '1', transform: 'translateY(0)' }
        },
        slideInRight: {
          '0%': { opacity: '0', transform: 'translateX(20px)' },
          '100%': { opacity: '1', transform: 'translateX(0)' }
        },
        scaleIn: {
          '0%': { opacity: '0', transform: 'scale(0.95)' },
          '100%': { opacity: '1', transform: 'scale(1)' }
        },
        shimmer: {
          '0%': { backgroundPosition: '-200% 0' },
          '100%': { backgroundPosition: '200% 0' }
        },
        // M3 emphasized easing(cubic-bezier(0.2, 0, 0, 1)),用于强调型过渡
        glow: {
          '0%': { boxShadow: '0 2px 3px 0 rgb(0 0 0 / 0.30), 0 6px 10px 4px rgb(0 0 0 / 0.15)' },
          '100%': { boxShadow: '0 4px 5px 0 rgb(0 0 0 / 0.30), 0 8px 12px 6px rgb(0 0 0 / 0.15)' }
        }
      },
      backdropBlur: {
        xs: '2px'
      }
    }
  },
  plugins: []
}
