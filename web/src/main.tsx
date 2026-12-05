import React from 'react'
import ReactDOM from 'react-dom/client'
import App from './App'
import { AntdBridge } from './lib/antd'
import { initTheme } from './lib/theme'
import { AppearanceProvider } from './theme/AppearanceProvider'
import ErrorBoundary from './components/ErrorBoundary'
import { installNativePickDir } from './api/native'
import './styles.css'
import './pages.css'

// REQ-133 桌面端原生目录选择：Tauri 壳内改写 api.pickProjectDir 走壳进程原生对话框
// （浏览器/web 部署无 __TAURI__ 全局，补丁自识别、行为不变）。须在任意页面渲染前安装。
installNativePickDir()

// 125 号 REQ-644：外观单源——风格包 × 明暗 由 AppearanceProvider 持有，
// ConfigProvider theme 经 buildAntdTheme 产出（基座期先用现值，零视觉变化）；
// 自研令牌侧由 Provider 注入 --oa-* CSS 变量，data-mode 为唯一主题属性（REQ-647 摘除 data-theme）。
function ThemedApp() {
  return (
    <AppearanceProvider>
      <AntdBridge />
      <ErrorBoundary>
        <App />
      </ErrorBoundary>
    </AppearanceProvider>
  )
}

initTheme()

ReactDOM.createRoot(document.getElementById('root')!).render(
  <React.StrictMode>
    <ThemedApp />
  </React.StrictMode>,
)
