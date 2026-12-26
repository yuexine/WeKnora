<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { ChevronDownIcon, InternetIcon, LockOnIcon, MailIcon } from 'tdesign-icons-vue-next'
import { normalizeMainLocale } from '@/i18n'
import BrandMark from '@/components/BrandMark.vue'
import Login from './Login.vue'
import LoginLake from './LoginLake.vue'

// Keep the custom page copy separate from the shared form's locale bundles.
const headings = {
  'zh-CN': ['欢迎登录', '智能知识平台'],
  'zh-TW': ['歡迎登入', '智慧知識平台'],
  'en-US': ['Welcome back', 'Intelligent knowledge platform'],
  'ru-RU': ['Добро пожаловать', 'Интеллектуальная платформа знаний'],
  'ko-KR': ['환영합니다', '지능형 지식 플랫폼'],
  'ja-JP': ['ようこそ', 'インテリジェントなナレッジプラットフォーム'],
}
const { locale } = useI18n()
const heading = computed(() => headings[normalizeMainLocale(locale.value)])
</script>

<template>
  <Login class="business-login" :lang="locale">
    <template #scene="{ languages, current, select }">
      <LoginLake />
      <header class="business-header">
        <BrandMark login light />
        <label class="locale-picker">
          <InternetIcon size="18px" aria-hidden="true" />
          <select :aria-label="$t('language.selectLanguage')" :value="current?.value"
            @change="select(($event.target as HTMLSelectElement).value)">
            <option v-for="lang in languages" :key="lang.value" :value="lang.value">{{ lang.label }}</option>
          </select>
          <ChevronDownIcon size="16px" aria-hidden="true" />
        </label>
      </header>
    </template>
    <template #loginHeading>
      <h1>{{ heading[0] }}</h1>
      <p>{{ heading[1] }}</p>
    </template>
    <template #emailIcon><MailIcon aria-hidden="true" /></template>
    <template #passwordIcon><LockOnIcon aria-hidden="true" /></template>
  </Login>
</template>

<style lang="less">
/* The public entry stays light even if the last workspace used a dark theme. */
.login-layout.business-login {
  --td-text-color-primary: #182520;
  --td-text-color-secondary: #52625b;
  --td-text-color-placeholder: #6f7774;
  --td-brand-color: #008451;
  --td-brand-color-hover: #006e44;
  --td-brand-color-active: #005936;
  --td-brand-color-disabled: #487565;
  --td-component-stroke: #cbd5d0;
  --td-bg-color-container: #fff;
  --td-bg-color-container-hover: #f3f7f5;
  --td-error-color: #b42318;
  --td-error-color-1: #fff2ef;
  --field-height: 48px;
  --header-top: clamp(20px, 4vh, 48px);
  --gutter: clamp(32px, 3.6vw, 72px);
  color-scheme: light;
  color: var(--td-text-color-primary);
  background: var(--td-bg-color-container);
  box-sizing: border-box;
  display: grid;
  grid-template-columns: minmax(0, 1fr) max(48%, 464px);
  padding: 0;

  // The default registration copy refers to WeKnora even on custom-branded deployments.
  &::before, .login-features, .register-cta__divider, .form-subtitle { display: none; }

  .business-header {
    position: absolute;
    inset: var(--header-top) var(--gutter) auto;
    z-index: var(--z-sticky);
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: var(--app-space-4);
    .wk-mark { max-width: min(38vw, 460px); gap: 10px; }
    .wk-mark:not(.named) img { width: clamp(132px, 11vw, 180px); max-height: 54px; }
    .wk-mark.named img { max-height: 40px; }
    .wk-mark.named span { font-size: var(--app-text-4xl); }
  }

  .locale-picker {
    display: flex;
    position: relative;
    align-items: center;
    flex-shrink: 0;
    color: var(--td-text-color-secondary);
    font-size: var(--app-text-base);
    svg { position: absolute; pointer-events: none; }
    svg:last-child { right: 0; }
    select {
      appearance: none;
      color: inherit;
      background: transparent;
      border: 0;
      padding: 0 22px 0 26px;
      min-height: 44px;
      font: inherit;
      cursor: pointer;
      border-radius: var(--app-radius-xs);
    }
    &:hover { color: var(--td-brand-color); }
  }

  :is(select, button, a):focus-visible {
    outline: 2px solid var(--td-brand-color);
    outline-offset: 3px;
  }

  .form-section {
    align-items: center;
    min-width: 0;
    order: 0;
    padding: calc(var(--header-top) + 64px) var(--gutter);
    .form-panel {
      max-width: clamp(380px, 28vw, 440px);
      min-width: 0;
      margin: 0;
    }
    .form-card {
      padding: 0;
      background: none;
      box-shadow: none;
      overflow-wrap: anywhere;
    }
  }

  .form-header {
    text-align: left;
    margin-bottom: var(--app-space-8);
    h1, .form-title {
      font-size: clamp(30px, 2.4vw, 36px);
      font-weight: 600;
      line-height: 1.3;
      margin: 0;
    }
    p {
      margin: var(--app-space-2) 0 0;
      color: var(--td-text-color-secondary);
      font-size: var(--app-text-lg);
      line-height: 1.5;
    }
    &:lang(zh) h1 { letter-spacing: .04em; }
    &:lang(zh) p { letter-spacing: .08em; }
  }

  .form-content {
    .t-form__item { margin-bottom: var(--app-space-6); }
    .t-form__label {
      min-height: 0;
      line-height: 1.5;
      font-size: var(--app-text-lg);
      font-weight: 500;
      margin-bottom: var(--app-space-2);
      white-space: normal;
    }
    .t-form__label--required label::before { display: none; }
    .t-input {
      height: var(--field-height);
      border-radius: var(--app-radius-md);
      padding-inline: 14px;
      transition: border-color var(--app-motion-fast), box-shadow var(--app-motion-fast);
      .t-input__inner { font-size: var(--app-text-xl); color: var(--td-text-color-primary); }
      .t-input__prefix { margin-right: 10px; }
      // Enlarge the password toggle hit area without scaling its icon.
      .t-input__suffix .t-icon { padding: 10px; margin: -10px; }
      &:hover { border-color: #779b8a; }
      &:focus-within { border-color: var(--td-brand-color); }
    }
    .t-is-error .t-input {
      border-color: var(--td-error-color);
      &:focus-within { box-shadow: 0 0 0 3px var(--td-error-color-1); }
    }
    /* Make room for multi-line password rules without covering the next field. */
    .t-form__item.t-form__item-with-extra { margin-bottom: var(--app-space-3); }
    .t-input__extra {
      position: static;
      margin-top: var(--app-space-1);
      white-space: normal;
    }
    .submit-button {
      margin: var(--app-space-2) 0 0;
      height: var(--field-height);
      font-size: var(--app-text-xl);
      font-weight: 600;
      color: white;
      transition: background-color var(--app-motion-base), border-color var(--app-motion-base);
      &:lang(zh) { letter-spacing: .16em; text-indent: .16em; }
    }
    .register-cta { margin-top: var(--app-space-3); }
    .oidc-divider {
      margin: var(--app-space-5) 0 var(--app-space-4);
      color: var(--td-text-color-secondary);
      &::before { border-color: #e5ebe8; }
      span { background: var(--td-bg-color-container); }
    }
    .register-cta__button, .oidc-button {
      min-height: var(--field-height);
      height: auto;
      padding-block: 10px;
      white-space: normal;
      color: var(--td-text-color-primary);
      background: var(--td-bg-color-container);
      border: 1px solid var(--td-component-stroke);
      &:hover { background: var(--td-bg-color-container-hover); }
    }
    .form-footer {
      border: none;
      padding: 0;
      .link-button { display: inline-block; padding-block: var(--app-space-1); }
    }
  }

  @media (max-height: 800px) {
    --field-height: 44px;
    --header-top: 16px;
    .form-header { margin-bottom: var(--app-space-6); }
    .form-content .t-form__item { margin-bottom: var(--app-space-5); }
    .form-section { padding-block: 72px var(--app-space-8); }
  }

  @media (max-width: 860px) {
    --gutter: clamp(24px, 6vw, 48px);
    grid-template-columns: minmax(0, 1fr);
    grid-template-rows: auto auto 1fr;
    .business-header {
      position: static;
      margin: var(--app-space-4) var(--gutter) 0;
      gap: var(--app-space-2);
      .wk-mark { max-width: 100%; gap: var(--app-space-2); }
      .wk-mark:not(.named) img { width: 124px; }
      .wk-mark.named img { max-height: 30px; }
      .wk-mark.named span { font-size: clamp(var(--app-text-xl), 5vw, var(--app-text-2xl)); }
    }
    .form-section {
      padding: clamp(24px, calc(20vh - 94px), 100px) var(--gutter) var(--app-space-8);
      .form-panel { max-width: 420px; }
    }
  }

  @media (max-height: 480px) {
    .business-header { margin-top: 0; }
    .form-header { margin-bottom: var(--app-space-4); }
    .form-header h1 { font-size: var(--app-text-4xl); }
    .form-header p { display: none; }
    .form-section { padding-block: 56px var(--app-space-3); }
    .form-content .t-form__label { margin-bottom: var(--app-space-1); }
    @media (max-width: 860px) {
      .form-section { padding-block: var(--app-space-3); }
    }
  }

  @media (prefers-reduced-motion: reduce) {
    .form-content :is(.t-input, .t-button, .link-button) { transition: none; }
  }
}
</style>
