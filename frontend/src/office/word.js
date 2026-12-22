import './word.css'
import { routeOffice } from './route.js'
// WeKnora 0.9.1. Only use the completed, visible answer belonging to this toolbar.
// The exporter works locally. Only explicit file turns use the same-site agent endpoint.
const selector = '.bot_msg:not(.is-embedded) .answer-toolbar';
function content(bar) {
  const parent = bar.parentElement;
  return parent?.querySelector(':scope > .answer-content.markdown-content > div, :scope > .content-wrapper > .ai-markdown-template');
}
function attach(bar) {
  if (bar.querySelector(':scope > .wk-docx') || !content(bar)) return;
  const button=document.createElement('button');
  button.type='button';
  button.className='wk-docx';
  button.setAttribute('aria-label','下载 Word');
  button.title='导出本条回答的文字、列表和表格为 .docx。按住 Shift 可包含导出说明。';
  button.textContent='下载 Word';
  button.onclick=async e=>{
    e.stopPropagation();
    const root=content(bar);
    if (!root || button.disabled) return;
    const copy=root.cloneNode(true);
    button.disabled=true;
    button.textContent='正在生成…';
    try {
      const {download}=await import('./make-word.js');
      await download(copy,e.shiftKey);
      button.textContent='已生成';
    } catch(err) {
      console.error('Word generation failed',err.name);
      button.textContent='重试下载';
      button.title='未能生成 Word 文件，请刷新页面后重试';
    } finally {
      button.disabled=false;
      setTimeout(()=>{if (!button.disabled) button.textContent='下载 Word'},2200);
    }
  };
  bar.appendChild(button);
}
function scan(node) {
  if(!location.pathname.startsWith('/platform/chat') || node.nodeType!==1)return;
  if(node.matches(selector))attach(node);
  if(node.matches('.bot_msg, .markdown-content, .content-wrapper, .answer-content > div')) {
    const bar=node.closest('.bot_msg')?.querySelector('.answer-toolbar');
    if(bar)attach(bar);
  }
  node.querySelectorAll(selector).forEach(attach);
}
new MutationObserver(list=>{
  for(const record of list)for(const n of record.addedNodes)scan(n);
}).observe(document.body,{subtree:true,childList:true});
scan(document.body);

// Convert explicit office-delivery turns only. The saved selector stays on Quick Answer.
// Same-origin POST to the stock agent endpoint, unchanged user text, model, scope and attachments.
function showOfficeNotice(){
  document.getElementById('wk-file-turn')?.remove();
  const el=document.createElement('div');
  el.id='wk-file-turn';
  el.setAttribute('role','status');
  el.textContent='本次由智能推理生成文件，普通提问仍用快速问答';
  el.style.cssText='position:fixed;z-index:20000;left:50%;transform:translateX(-50%);top:18px;background:var(--td-bg-color-container,white);color:var(--td-text-color-primary,#192939);box-shadow:0 3px 14px #0002;border:1px solid var(--td-component-stroke,#dde4e4);padding:10px 16px;font-size:14px;line-height:21px;border-radius:8px;width:max-content;max-width:85vw;pointer-events:none';
  document.body.appendChild(el);
  setTimeout(()=>el.remove(),5000);
}
if (typeof window!=='undefined' && window.self===window.top) {
  const original=window.fetch;
  window.fetch=function(input, init) {
    let turn=null;
    if(location.pathname.startsWith('/platform/chat')) {
      try { turn=routeOffice(input,init,location.origin); } catch {}
    }
    if(!turn)return Reflect.apply(original,this,arguments);
    try{showOfficeNotice()}catch{}
    return Reflect.apply(original,this,turn);
  };
}
