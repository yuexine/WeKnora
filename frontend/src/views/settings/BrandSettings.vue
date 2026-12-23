<template>
  <div class="wk-brand">
    <h2>品牌设置</h2>
    <p>统一设置登录页和所有工作空间的品牌。保存后对所有用户生效。</p>
    <div v-if="error" class="retry" role="alert">{{ error }} <t-button variant="outline" @click="reload">重新加载</t-button></div>
    <t-loading v-else-if="!saved.revision" text="正在加载" />
    <form v-else @submit.prevent="submit">
      <div class="line">
        <div><label for="brand-name">系统名称</label><p>显示在导航栏、登录页和浏览器标签页</p></div>
        <t-input id="brand-name" v-model="draft.system_name" :maxlength="40" :disabled="busy" placeholder="请输入系统名称" />
      </div>
      <div v-for="item in fields" :key="item.key" class="line">
        <div><strong>{{ item.label }}</strong><p>{{ item.hint }}</p></div>
        <div class="actions">
          <span class="thumb" :class="{ night: item.key==='logo_dark' }">
            <img :src="sample(item.key)" :alt="item.label" :class="{ invert: item.key==='logo_dark' && !draft.logo_dark && !draft.logo, icon:item.key==='favicon' }" />
          </span>
          <input hidden type="file" :accept="item.key==='favicon'?'.ico,.png':'.png,.jpg,.jpeg,.svg'" :aria-label="item.label" @change="choose($event,item.key)" />
          <t-button variant="outline" :disabled="busy" @click="openPicker($event)">{{ draft[item.key] ? '更换图片' : '上传图片' }}</t-button>
          <t-button variant="text" :disabled="busy || !draft[item.key]" @click="draft[item.key]=''">恢复默认</t-button>
        </div>
      </div>
      <div class="heading"><strong>效果预览</strong><t-radio-group v-model="night" variant="default-filled">
        <t-radio-button :value="0">浅色</t-radio-button><t-radio-button :value="1">深色</t-radio-button>
      </t-radio-group></div>
      <div class="preview" :class="{ night }">
        <div class="bar"><i></i><i></i><i></i><span><img :src="sample('favicon')" alt="" />{{ displayName }}</span></div>
        <div class="nav">
          <img v-if="previewLogo || displayName==='WeKnora'" :src="previewLogo || defaultLogo" alt="" :class="{ invert:night && !previewLogo }" />
          <b v-if="displayName!=='WeKnora'">{{ displayName }}</b>
        </div>
      </div>
      <footer>
        <t-button variant="text" :disabled="busy" @click="reset">恢复全部默认</t-button>
        <span></span>
        <t-button variant="outline" :disabled="busy || !dirty" @click="draft={...saved}">取消修改</t-button>
        <t-button theme="primary" type="submit" :loading="saving" :disabled="busy || !dirty || !draft.system_name.trim()">保存修改</t-button>
      </footer>
    </form>
  </div>
</template>
<script setup lang="ts">
import { computed, ref } from 'vue'
import { MessagePlugin } from 'tdesign-vue-next'
import { defaults, defaultLogo, defaultIcon, loadBrand, saveBrand, type ImageKey } from '@/branding'
import { prepareImage } from '@/brand-image'
const fields: {key:ImageKey;label:string;hint:string}[] = [
  { key:'logo', label:'系统 Logo', hint:'用于登录页左上角和浅色导航栏。支持 PNG、JPG 或静态 SVG，建议透明背景，最大 2 MB' },
  { key:'logo_dark', label:'深色模式 Logo（可选）', hint:'留空时沿用系统 Logo，支持相同格式' },
  { key:'favicon', label:'浏览器图标', hint:'正方形 PNG 或 ICO，建议 64 × 64 像素，最大 2 MB' }
]
const saved = ref({...defaults}), draft = ref({...defaults})
const night = ref(0), saving = ref(false), preparing = ref(false), error = ref('')
const busy = computed(() => saving.value || preparing.value)
const displayName = computed(() => draft.value.system_name.trim() || 'WeKnora')
const previewLogo = computed(() => (night.value && draft.value.logo_dark) || draft.value.logo)
const dirty = computed(() => draft.value.system_name.trim() !== saved.value.system_name || fields.some(f => draft.value[f.key] !== saved.value[f.key]))
function sample(key: ImageKey) {
  return draft.value[key] || (key==='favicon' ? defaultIcon : draft.value.logo || defaultLogo)
}
function openPicker(event:MouseEvent) {
  (event.currentTarget as HTMLElement).parentElement?.querySelector('input')?.click()
}
function reset() {
  draft.value = {...defaults, revision:saved.value.revision}
  MessagePlugin.info('已预览默认品牌，点击保存修改后生效')
}
async function reload() {
  error.value = ''
  try { saved.value = await loadBrand(); draft.value = {...saved.value} }
  catch { error.value = '品牌设置暂时无法加载。' }
}
void reload()
async function choose(e: Event, key:ImageKey) {
  const el = e.target as HTMLInputElement
  const file = el.files?.[0]
  el.value = ''
  if (!file || busy.value) return
  preparing.value = true
  try { draft.value[key] = await prepareImage(file, key === 'favicon') }
  catch (err:any) { MessagePlugin.error(err.message || '无法读取图片') }
  finally { preparing.value = false }
}
async function submit() {
  if (busy.value || !dirty.value || !draft.value.system_name.trim()) return
  saving.value = true
  try {
    saved.value = await saveBrand({...draft.value,system_name:draft.value.system_name.trim()})
    draft.value = {...saved.value}
    MessagePlugin.success('品牌设置已保存')
  } catch (err:any) {
    if (err.status === 409) error.value = '其他管理员已修改品牌，请重新加载后再编辑。'
    else MessagePlugin.error(err.status===400 ? '请检查系统名称和图片格式' : '保存失败，请检查权限或稍后重试')
  } finally { saving.value = false }
}
</script>
<style scoped>
.wk-brand { color:var(--td-text-color-primary); font-size:var(--app-text-base); max-width:880px; }
h2 { font-size:var(--app-text-3xl); font-weight:600; margin:0; }
p { font-size:var(--app-text-md); line-height:1.6; color:var(--td-text-color-secondary); margin:5px 0 0; }
form { margin-top:20px; }
strong,label { font-weight:550; }
.line,.actions,.heading,footer,.bar,.bar span,.nav,.thumb,.retry { display:flex; align-items:center; gap:10px; }
.line,.heading { justify-content:space-between; padding:18px 0; }
.line { border-top:1px solid var(--td-component-stroke); flex-wrap:wrap; }
.line :deep(.t-input__wrap) { width: min(310px,100%); }
.actions { flex-wrap:wrap; }
.thumb { width:110px; height:50px; justify-content:center; background:#fff; border:1px solid var(--td-component-stroke); border-radius:var(--app-radius-md); }
.thumb img,.nav img { max-width:96px; max-height:32px; }
.thumb img.icon { max-width:28px; max-height:28px; }
.preview { background:white; color:#222; border:1px solid var(--td-component-stroke); border-radius:var(--app-radius-lg); overflow:hidden; }
.night { background:#202124; color:#fff; }
.bar { padding:9px 15px 0; background:#8a96a620; gap:5px; }
.bar i { border-radius:50%; background:#8a96a675; width:8px; height:8px; }
.bar span { margin-left:10px; background:white; color:#222; border-radius:var(--app-radius-md) var(--app-radius-md) 0 0; font-size:var(--app-text-sm); padding:7px 15px; min-width:120px; overflow-wrap:anywhere; }
.night .bar span { background:#202124; color:white; }
.bar img { width:16px; height:16px; }
.nav { min-height:66px; padding:0 20px; font-size:var(--app-text-xl); overflow-wrap:anywhere; }
.invert { filter:invert(1) hue-rotate(180deg); }
footer { margin-top:14px; flex-wrap:wrap; position:sticky; bottom:0; padding:12px 0; background:var(--td-bg-color-container); z-index:2; }
footer span { flex:1; }
.retry { padding:30px 0; }
</style>
