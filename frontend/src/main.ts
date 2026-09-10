/**
 * 应用入口：装配 Pinia、路由与 Element Plus。
 *
 * 说明：Element Plus 采用全量引入，M7 细化页面时按需改为
 * unplugin-vue-components 自动导入以减小包体。
 */
import ElementPlus from 'element-plus'
import zhCn from 'element-plus/es/locale/lang/zh-cn'
import 'element-plus/dist/index.css'
import { createPinia } from 'pinia'
import { createApp } from 'vue'

import App from './App.vue'
import router from './router'

const app = createApp(App)

app.use(createPinia())
app.use(router)
app.use(ElementPlus, { locale: zhCn })

app.mount('#app')
