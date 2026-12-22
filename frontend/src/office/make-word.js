import {Document,Paragraph,TextRun,HeadingLevel,AlignmentType,LevelFormat,
 Table,TableCell,TableLayoutType,TableRow,WidthType,BorderStyle,Packer} from 'docx';
const font = {ascii:'Times New Roman',hAnsi:'Times New Roman',eastAsia:'宋体',cs:'Times New Roman'};
const clean = s=>s.replace(/[\x00-\x08\x0b\x0c\x0e-\x1f\uFFFE\uFFFF]/g,'');
const text = n=>clean(n.textContent).trim();
function runs(node,style={},target=[]) {
  if (node.nodeType===3) {
    const value=clean(node.data).replace(/\r?\n/g,' ');
    if(value)target.push(new TextRun({text:value,font,...style}));
    return target;
  }
  const t=node.tagName;
  if(t==='BR')target.push(new TextRun({break:1}));
  else if(t==='IMG')target.push(new TextRun({text:node.alt?'['+clean(node.alt)+']':'[图片]',font}));
  else if(t==='HR')target.push(new TextRun({text:'______________________________________',break:1,font}));
  else if(t!=='OL'&&t!=='UL'&&t!=='TABLE') {
    const fmt={...style};
    if(t==='P'&&target.length)target.push(new TextRun({break:1}));
    if(t==='STRONG'||t==='B')fmt.bold=true;
    if(t==='I'||t==='EM')fmt.italics=true;
    if(t==='DEL'||t==='S')fmt.strike=true;
    if(t==='CODE')Object.assign(fmt,{font:{...font,ascii:'Consolas',hAnsi:'Consolas'},size:21});
    for(const c of node.childNodes)runs(c,fmt,target);
  }
  return target;
}
// Letter width minus the 1" margins used in compose(). Size in twentieths of a point.
const usable = 12240-2*1440;
function grid(rows,cols) {
  const weights=Array(cols).fill(4);
  for(const tr of rows) Array.from(tr.cells).forEach((cell,k)=>{
    let units=0;
    for(const c of text(cell)) {
      units+=c.codePointAt(0)>255?2:1;
      if(units>=32)break;
    }
    weights[k]=Math.max(weights[k],units+2);
  });
  const reserved=Math.min(850, Math.floor(usable*0.50/cols));
  const total=weights.reduce((a,b)=>a+b,0);
  const widths=weights.map(w=>reserved+Math.floor((usable-reserved*cols)*w/total));
  widths[widths.indexOf(Math.max(...widths))]+=usable-widths.reduce((a,b)=>a+b,0);
  return widths;
}
function table(n) {
  const border={style:BorderStyle.SINGLE,color:'CBD6DF',size:5};
  const rowNodes=[...n.rows];
  const cols=rowNodes.reduce((m,r)=>Math.max(m,r.cells.length),1);
  const columnWidths=grid(rowNodes,cols);
  const cellPad=cols>8?45:85;
  const size=cols>8?18:cols>6?20:22;
  const align={left:AlignmentType.LEFT,right:AlignmentType.RIGHT,center:AlignmentType.CENTER};
  const rows=rowNodes.map((tr,i)=>{
    const head=i===0 && tr.querySelector('th')!==null;
    return new TableRow({tableHeader:head,cantSplit:text(tr).length<160,children:Array.from(tr.cells,(el,k)=>{
      const numeric=/^[-+−(]?[¥￥$€]?\s*[\d,.]+(?:\s*[%％])?\)?$/.test(text(el));
      const alignment=align[el.getAttribute('align')||el.style.textAlign]||
        (head?AlignmentType.CENTER:numeric?AlignmentType.RIGHT:AlignmentType.LEFT);
      return new TableCell({
        width:{size:columnWidths[k],type:WidthType.DXA},
        shading:head?{fill:'E4EDF5'}:undefined,
        children:[new Paragraph({spacing:{before:40,after:40,line:270},keepNext:head,alignment,
          children:runs(el,{bold:head,size,...(head?{color:'203951'}:{})})})]
      });
    })});
  });
  return new Table({width:{size:usable,type:WidthType.DXA},layout:TableLayoutType.FIXED,columnWidths,rows,
    margins:{left:cellPad,right:cellPad,top:40,bottom:40},
    borders:Object.fromEntries(['top','bottom','left','right','insideVertical','insideHorizontal'].map(k=>[k,border]))});
}
export function compose(root,full=false) {
  root.querySelectorAll('button,script,style,svg,iframe,template,.copy-btn,.code-header,[aria-hidden=true],.katex-mathml').forEach(n=>n.remove());
  let nodes=[...root.children];
  // Only strip a separated, explicit "how to export" appendix. Shift-click keeps every block.
  const end=nodes.findIndex(n=>/^H[1-6]$/.test(n.tagName)&&/^关于导出\s*Word\s*的说明$/i.test(text(n)));
  if(!full&&end>0&&nodes[end-1].tagName==='HR'&&/没有可用的文档生成|无法直接生成/.test(text(nodes[end+1]||root))) {
    const start=nodes.findIndex(n=>n.tagName==='H1');
    nodes=nodes.slice(start>0&&nodes[start-1].tagName==='HR'?start:0,end-1);
  }
  const titleEl=nodes.find(n=>n.tagName==='H1')||nodes.find(n=>/^H[1-3]$/.test(n.tagName));
  const title=(titleEl?text(titleEl):'WeKnora 回答').slice(0,90);
  const sections=[],numbers=[];
  const p=options=>sections.push(new Paragraph({widowControl:true,...options}));
  function block(n,depth=0) {
    const t=n.tagName;
    if(!t||t==='HR')return;
    if(/^H[1-6]$/.test(t)) {
      const first=n===titleEl&&sections.length===0;
      const lvl=Number(t[1]);
      const heading=first?HeadingLevel.TITLE:(lvl<=2?HeadingLevel.HEADING_1:HeadingLevel.HEADING_2);
      p({heading,keepNext:true,keepLines:true,alignment:first?AlignmentType.CENTER:AlignmentType.LEFT,
         spacing:{before:first?0:210,after:first?220:100},
         children:runs(n,{bold:true,size:first?36:lvl<=2?30:26,color:'161616'})});
    } else if(t==='OL'||t==='UL') {
      const ref='list-'+numbers.length, ordered=t==='OL';
      const left=460+depth*360;
      numbers.push({reference:ref,levels:[{level:0,format:ordered?LevelFormat.DECIMAL:LevelFormat.BULLET,
        text:ordered?'%1.':'•',start:ordered?n.start:1,alignment:AlignmentType.LEFT,
        style:{paragraph:{indent:{left,hanging:420}},run:{font,size:24}}}]});
      for (const li of n.children) {
        const question=text(li).includes('□');
        const parts=runs(li);
        p({numbering:{reference:ref,level:0},children:parts,
          keepLines:text(li).length<480,spacing:{before:30,after:125,line:question?310:270}});
        for(const nested of li.querySelectorAll(':scope > ul,:scope > ol,:scope > table,:scope > .chat-markdown-table'))block(nested,depth+1);
      }
    } else if(t==='TABLE') {
      if(n.rows.length)sections.push(table(n));
    } else if(t==='PRE') {
      const code=n.querySelector('code')||n;
      const lines=clean(code.textContent).trimEnd().split('\n');
      for (const line of lines)p({spacing:{after:0,before:0},children:[
        new TextRun({text:line,size:20,font:{...font,ascii:'Consolas',hAnsi:'Consolas'}})]});
    } else if(['DIV','SECTION','ARTICLE','BLOCKQUOTE','FIGURE'].includes(t)&&n.querySelector(':scope > :is(div,p,ul,ol,table,pre,h1,h2,h3,blockquote)')) {
      for(const c of n.childNodes) {
        if(c.nodeType===1)block(c,depth);
        else if(c.nodeType===3&&text(c))p({children:runs(c)});
      }
    } else if(text(n)||n.querySelector('img')) {
      p({children:runs(n),keepNext:text(n).length<35&&/[：:]$/.test(text(n))});
    }
  }
  nodes.forEach(n=>block(n));
  if(!sections.length&&text(root))p({children:runs(root)});
  if(!sections.length)throw Error('Empty answer');
  const doc=new Document({title,creator:'WeKnora',
    styles:{default:{document:{run:{font,size:24,color:'161616'},paragraph:{spacing:{line:264,after:120}}},
      title:{run:{font,size:36,bold:true,color:'161616'},paragraph:{spacing:{after:220}}},
      heading1:{run:{font,size:30,bold:true,color:'161616'}},heading2:{run:{font,size:26,bold:true,color:'161616'}}}},
    numbering:{config:numbers},
    sections:[{properties:{page:{size:{width:12240,height:15840},margin:{top:1440,bottom:1440,left:1440,right:1440}}},children:sections}]});
  const name=title.replace(/[\\/:*?"<>|\u202a-\u202e\u2066-\u2069]/g,' ').trim().replace(/[\s.]+$/,'').slice(0,66);
  return {doc,filename:(name||'WeKnora 回答')+'.docx'};
}
export async function download(root,full) {
  const {doc,filename}=compose(root,full);
  const blob=await Packer.toBlob(doc);
  const link=document.createElement('a');
  link.href=URL.createObjectURL(blob);
  link.download=filename;
  document.body.appendChild(link);
  link.click();
  link.remove();
  setTimeout(()=>URL.revokeObjectURL(link.href),45000);
}
