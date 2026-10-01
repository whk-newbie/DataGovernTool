/**
 * 应用入口：装配 Pinia、路由与 Element Plus。
 *
 * 说明：Element Plus 采用全量引入，M7 细化页面时按需改为
 * unplugin-vue-components 自动导入以减小包体。
 */
import ElementPlus from 'element-plus'
import zhCn from 'element-plus/es/locale/lang/zh-cn'
import 'element-plus/dist/index.css'
import './styles/index.css'
import { createPinia } from 'pinia'
import { createApp } from 'vue'

import { registerRefresher } from './api/refresh'
import App from './App.vue'
import router from './router'
import { permission } from './directives/permission'
import { useAuthStore } from './stores/auth'

const app = createApp(App)

app.use(createPinia())
// 令牌刷新实现注册到 API 客户端（单飞）：必须早于任何请求发出。
registerRefresher(() => useAuthStore().refreshSession())
app.use(router)
// size: 'small' 是**全局默认尺寸**：此前各页面有的写 size="small"、有的用默认（default），
// 同一行里就出现两种按钮高度。默认统一后，即使某页漏写 size 也不会与其它页不一致。
app.use(ElementPlus, { locale: zhCn, size: 'small' })
app.directive('permission', permission)

app.mount('#app')
