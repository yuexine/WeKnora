<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { ChevronDownIcon, InternetIcon, LockOnIcon, MailIcon } from 'tdesign-icons-vue-next'
import { normalizeMainLocale } from '@/i18n'
import BrandMark from '@/components/BrandMark.vue'
import Login from './Login.vue'

// Keep the custom page copy separate from the shared form's locale bundles.
const headings = {
  'zh-CN': ['欢迎登录', '企业智能知识平台'],
  'zh-TW': ['歡迎登入', '企業智慧知識平台'],
  'en-US': ['Welcome back', 'Enterprise knowledge platform'],
  'ru-RU': ['Добро пожаловать', 'Корпоративная платформа знаний'],
  'ko-KR': ['환영합니다', '기업용 지능형 지식 플랫폼'],
  'ja-JP': ['ようこそ', '企業向けナレッジプラットフォーム'],
}
const { locale } = useI18n()
const heading = computed(() => headings[normalizeMainLocale(locale.value)])
</script>

<template>
  <Login class="business-login" :lang="locale">
    <template #scene="{ languages, current, select }">
      <!-- Each corner scales with the paper underneath, even on portrait displays. -->
      <svg class="paper upper" aria-hidden="true" viewBox="0 0 836 470.5" preserveAspectRatio="none">
        <path pathLength="100" d="M496 0 Q644 164 836 340" />
      </svg>
      <svg class="paper lower" aria-hidden="true" viewBox="0 0 836 564.6" preserveAspectRatio="none">
        <path pathLength="100" d="M0 187 C163 247 238 293 345 386" />
      </svg>

      <header class="business-header">
        <BrandMark login light />
        <label class="locale-picker">
          <InternetIcon aria-hidden="true" />
          <select :aria-label="$t('language.selectLanguage')" :value="current?.value"
            @change="select(($event.target as HTMLSelectElement).value)">
            <option v-for="lang in languages" :key="lang.value" :value="lang.value">{{ lang.label }}</option>
          </select>
          <ChevronDownIcon aria-hidden="true" />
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
/* Limit palette and TDesign overrides to this route. Never change the workspace theme. */
.login-layout.business-login {
  --td-text-color-primary: #091422;
  --td-text-color-secondary: #475360;
  --td-text-color-placeholder: #69717b;
  --td-brand-color: #102438;
  --td-brand-color-hover: #1f3c55;
  --td-brand-color-active: #091827;
  --td-brand-color-disabled: #526273;
  --td-component-stroke: #c8cfd7;
  --td-bg-color-container: #fff;
  --td-bg-color-container-hover: #f4f6f8;
  --td-error-color: #b42318;
  --td-error-color-1: #fff2ef;
  --field-height: clamp(48px, 3.8vw, 64px);
  color-scheme: light;
  color: var(--td-text-color-primary);
  background: #fdfdfd;
  box-sizing: border-box;
  display: grid;
  grid-template-columns: minmax(0, 1fr);
  place-items: center;
  padding: clamp(94px, 11vh, 136px) 24px clamp(64px, 14vh, 156px);

  &::before, .login-features { display: none; }

  .paper {
    position: absolute;
    pointer-events: none;
    width: 50%;
    background: url('@/assets/img/login-paper.webp') no-repeat;
    &.upper {
      top: 0;
      right: 0;
      height: min(50%, 40vw);
      background-size: 200% 200%;
      background-position: top right;
      mask-image: linear-gradient(225deg, black 55%, transparent 75%);
    }
    &.lower {
      bottom: 0;
      left: 0;
      height: min(60%, 48vw);
      background-size: 200% calc(100% / .6);
      background-position: bottom left;
      mask-image: linear-gradient(45deg, black 55%, transparent 75%);
    }
    path {
      fill: none;
      stroke: #fffcee;
      stroke-width: 2;
      stroke-linecap: round;
      stroke-dasharray: 12 112;
      vector-effect: non-scaling-stroke;
      filter: drop-shadow(0 0 4px #ffcd73);
      animation: wk-paper-light 12s linear infinite;
    }
    &.lower path { animation-delay: -6s; }
  }

  .business-header {
    position: absolute;
    inset: clamp(20px, 4.8vh, 52px) clamp(22px, 3.6vw, 72px) auto;
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 16px;
    .wk-mark { max-width: min(50vw, 460px); }
    .wk-mark:not(.named) img { width: clamp(125px, 13.5vw, 226px); max-height: 72px; }
    .wk-mark.named img { max-height: 46px; }
  }

  .locale-picker {
    display: flex;
    position: relative;
    align-items: center;
    font-size: clamp(15px, 1.25vw, 20px);
    svg { position: absolute; pointer-events: none; font-size: 1.22em; }
    svg:last-child { right: 0; }
    select {
      appearance: none;
      color: inherit;
      background: transparent;
      border: 0;
      padding: 0 1.45em 0 1.65em;
      min-height: 44px;
      font: inherit;
      cursor: pointer;
      border-radius: var(--app-radius-xs);
      &:focus-visible { outline: 2px solid var(--td-brand-color); outline-offset: 4px; }
    }
  }

  .form-section {
    width: min(100%, clamp(410px, 33vw, 552px));
    padding: 0;
    order: 0;
    .form-panel { max-width: none; margin: 0; }
    .form-card {
      padding: 0;
      background: none;
      box-shadow: none;
      overflow-wrap: anywhere;
    }
  }

  .form-header {
    margin-bottom: clamp(28px, 4.5vh, 46px);
    h1, .form-title {
      font-size: clamp(34px, 3.7vw, 60px);
      font-weight: 650;
      line-height: 1.2;
      margin: 0;
    }
    p {
      margin: 10px 0 0;
      color: #4a515a;
      font-size: clamp(18px, 1.65vw, 27px);
      line-height: 1.5;
      letter-spacing: .02em;
    }
    &:lang(zh) h1 { letter-spacing: .06em; }
    &:lang(zh) p { letter-spacing: .15em; }
    .form-title { font-size: clamp(var(--app-text-4xl), 3vw, 32px); }
    .form-subtitle { font-size: var(--app-text-xl); }
  }

  .form-content {
    .t-form__item { margin-bottom: clamp(22px, 2.6vh, 30px); }
    .t-form__label {
      font-size: clamp(16px, 1.25vw, 20px);
      font-weight: 500;
      color: var(--td-text-color-primary);
      margin-bottom: 8px;
    }
    .t-form__label--required label::before { display: none; }
    .t-input {
      height: var(--field-height);
      border-radius: var(--app-radius-md);
      padding-inline: clamp(14px, 1.3vw, 22px);
      background: #fff;
      border-color: var(--td-component-stroke);
      &:hover { border-color: #748698; }
      &:focus-within { border-color: var(--td-brand-color); }
      .t-input__inner { font-size: clamp(16px, 1.22vw, 20px); color: var(--td-text-color-primary); }
      .t-input__prefix { margin-right: .85em; }
      .t-icon { color: #3d4650; font-size: clamp(20px, 1.5vw, 25px); }
    }
    .t-is-error .t-input { border-color: var(--td-error-color); }
    .submit-button {
      margin: 10px 0 0;
      height: calc(var(--field-height) + 3px);
      border-radius: var(--app-radius-md);
      font-size: clamp(var(--app-text-2xl), 1.65vw, 28px);
      font-weight: 600;
      color: white;
      transition: background-color var(--app-motion-base), box-shadow var(--app-motion-base);
      &:lang(zh) { letter-spacing: .35em; text-indent: .35em; }
      &:hover { box-shadow: 0 6px 16px #10243822; }
    }
    .register-cta, .oidc-divider { margin-top: 20px; }
    .register-cta__divider span, .oidc-divider span { background: #fdfdfd; }
    .register-cta__button, .oidc-button {
      color: var(--td-brand-color);
      background: #fff;
      border: 1px solid var(--td-component-stroke);
      border-radius: var(--app-radius-md);
      &:hover { background: #f4f6f8; }
    }
  }

  @media (max-width: 640px) {
    padding: 96px 24px 74px;
    .paper.upper { opacity: .42; }
    .business-header { top: 18px; }
    .business-header .wk-mark.named img { max-height: 32px; }
    .locale-picker { font-size: var(--app-text-base); }
    .form-header { margin-bottom: 26px; }
    .form-header .form-subtitle { letter-spacing: normal; }
    .form-content .t-form__label { min-height: 0; line-height: 1.5; }
  }

  @media (max-height: 740px) {
    padding-block: 84px 32px;
    .business-header { top: 16px; }
    .form-header { margin-bottom: 24px; }
    .form-header h1 { font-size: clamp(30px, 4vw, 40px); }
    .form-header p { margin-top: 4px; font-size: var(--app-text-xl); }
  }

  @media (max-height: 480px) and (min-width: 600px) {
    --field-height: 42px;
    padding-block: 62px 12px;
    .business-header { top: 8px; }
    .business-header .wk-mark img { max-height: 38px; }
    .form-header { margin-bottom: 12px; }
    .form-header h1 { font-size: var(--app-text-4xl); }
    .form-header p { display: none; }
    .form-content .t-form__label { min-height: 0; margin-bottom: 4px; line-height: 1.4; }
    .form-content .t-form__item { margin-bottom: 20px; }
    .form-content .submit-button { margin-top: 0; }
  }

  @media (prefers-reduced-motion: reduce) {
    .paper path { animation: none; display: none; }
    .form-content .submit-button { transition: none; }
  }
}

@keyframes wk-paper-light {
  from { stroke-dashoffset: 12; opacity: 0; }
  12%, 80% { opacity: 1; }
  to { stroke-dashoffset: -100; opacity: 0; }
}
</style>
