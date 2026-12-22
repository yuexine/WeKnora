function wantsOfficeFile(input) {
  if (typeof input!=='string') return false;
  const q=input.normalize('NFKC').replace(/```[\s\S]*?```/g,' ').replace(/^>.*$/gm,' ').toLowerCase();
  // A constraint such as "不要封面" can accompany an explicit request.
  if (/(?:(?:不(?:要|用|需要|必|想|能|允许)|无需|禁止|请勿|别)\s*(?:(?:为我|帮我|给我|直接|自动|再|实际|真的|去)\s*){0,3}(?:生成|导出|输出|编写|创建|交付|制作|做|保存|下载|转换|写入|写文件|打包|任何文件|文件|附件|word|excel|docx|xlsx|pptx?|pdf))|仅(?:需|要)?(?:回答|解释|分析|阅读)|只(?:要|需)?(?:介绍|讲|解释|分析|阅读|说|告诉|输出文字|提供步骤)|\b(?:do not|don't|no need to|without)\s+(?:create|make|generat|export|sav|convert)/.test(q)) return false;
  const fmt=/(?:\b(?:word|excel|powerpoint|pptx?|pdf|xlsx|docx)\b|电子表格|演示文稿|幻灯片|办公文档)/;
  if (!fmt.test(q))return false;
  if (/如何|怎样|怎么|方法|教程|操作步骤|流程是什么|为什么|报错|失败|不支持|支持.{0,12}(?:吗|么|[?])|(?:是什么|有什么区别)|\b(?:how (?:can|do|to)|tutorial|why does|troubleshoot)\b/.test(q) &&
      !/(?:请|帮我|替我|给我)(?:直接|立即|把|将|做|生成|制作|导出|创建|写|整理|输出|提供|新建)|直接(?:生成|制作|导出)/.test(q)) return false;
  const action=/(?:生成|导出|生成并下载|制作|导成|导为|另存为|帮我做|做份|出个|新建|另存|出一份|创建|做(?:个|一|份|成|下)|写(?:个|一|份|成|好)|编写|撰写|交付|可下载|打包|整理(?:成|为)|输出(?:成|为)?|转换?(?:成|为|到)|转(?=\s*(?:word|pdf|excel|ppt))|存为|保存(?:成|为)|给我(?:一|个|份)|\b(?:create|make|export|generate|convert|save as|build|produce|deliver)\b)/;
  return q.split(/[。\n;!?]/).some(s=>{
    if(!fmt.test(s))return false;
    if(/(?:如何|怎么|怎样|教程|工具推荐|示例代码|代码示例|哪种软件|能否支持|为什么|报错|失败|功能在哪|是否支持|\bhow to\b|(?:[写给段]|示例|的|提供|输出|提供一段)\s*(?:python|js)?\s*(?:代码|脚本))/.test(s))return false;
    if(/(?:读取|阅读|分析|解释|提取|解析|总结|比较|审阅|翻译|识别|检查|概括|查看|打开).{0,16}(?:word|excel|pptx?|pdf|xlsx|docx)/.test(s) &&
        !/(?:制作|导出|生成|写成|做成|转为|转成|转换为|整理成|保存为|另存为|输出为).{0,30}(?:word|excel|pptx?|pdf|docx|xlsx|电子表格|幻灯片|演示文稿)/.test(s))return false;
    if(/(?:用|使用)\s*(?:excel|word|ppt|pdf)\s*(?:怎么|如何|可以|能否|怎样|能不能)|^(?:你|你们|请问)?(?:能|可以|支持|会)(?:不?能|以)?(?:直接)?(?:生成|导出|制作|创建).{0,20}(?:吗|么)$/.test(s.trim()))return false;
    if(/(?:你|请问|你们)?(?:支持|能|可以|允许|会)(?:直接)?(?:生成|导出|制作|创建).{0,23}吗\s*$/.test(s.trim()) && !/(?:帮我|给我|为我)/.test(s))return false;
    if(/(?:用法|指令|命令|方法|步骤|软件|工具|插件|注意事项|接口|功能)(?:是|有|在|该|能|应该|[?]|$)/.test(s.trim())&&!/(?:请直接|帮我导出|帮我做成)/.test(s))return false;
    return action.test(s) || /(?:请|帮我|给我|麻烦).{0,12}(?:word|excel|pptx?|pdf|docx|xlsx).{0,8}(?:文档|表格|文件|版|报告|问卷)/.test(s);
  });
}
export function routeOffice(url,init,origin) {
  if(typeof url!=='string'||init?.method!=='POST'||typeof init.body!=='string'||!url.includes('/api/v1/knowledge-chat/'))return null;
  const dest=new URL(url,origin);
  if(dest.origin!==origin||!/^\/api\/v1\/knowledge-chat\/[a-z0-9-]+$/i.test(dest.pathname))return null;
  const body=JSON.parse(init.body);
  if(body.agent_id!=='builtin-quick-answer'||body.agent_enabled||body.agent_source_tenant_id||!wantsOfficeFile(body.query))return null;
  dest.pathname=dest.pathname.replace('/knowledge-chat/','/agent-chat/');
  body.agent_id='builtin-smart-reasoning';
  body.agent_enabled=true;
  return [dest.href,{...init,body:JSON.stringify(body)}];
}
