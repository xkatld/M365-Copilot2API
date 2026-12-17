import { proxy_text as tr } from "../i18n";
import { useCallback, useEffect, useRef, useState } from "react";
import { api } from "../api";

const POOL = "/api/admin/proxy-pool";
const MODES = {exclusive:"独占绑定",shared:"限量共享",round_robin:"自动轮询"};
const FLAGS = { autoBalance: "自动均衡", enabled: "启用代理池", replace: "故障替换", recover: "自动恢复" };
const LIMITS = { capacity: "单代理容量", interval: "检测间隔 秒", threshold: "失败阈值" };
const LIMIT_KEYS = Object.keys(LIMITS) as (keyof typeof LIMITS)[];
type Policy = {mode:keyof typeof MODES} & Record<keyof typeof FLAGS, boolean> & Record<keyof typeof LIMITS, number>;
type Proxy = {
  id: string;
  url: string;
  healthy: boolean;
  failures: number;
  latencyMs: number;
  checkedAt: string;
  accounts: string[];
};
type Push = (m: string, k?: "success" | "error" | "info") => void;

function endpoint(raw: string) {
  try {
    const url = new URL(raw);
    if (url.host && ["http:", "https:", "socks5:"].includes(url.protocol)) return `${url.protocol}//${url.host}`;
  } catch {}
  return "地址已隐藏";
}

function failure_reason(message: string) {
  if (/scheme|protocol|协议/i.test(message)) return "协议错误";
  if (/port|端口/i.test(message)) return "端口错误";
  if (/host|主机/i.test(message)) return "主机错误";
  return "导入失败，请检查地址";
}

export function ProxiesPage({ push }: { push: Push }) {
  const [rows, set_rows] = useState<Proxy[]>([]);
  const [waiting, set_waiting] = useState(0);
  const [policy, set_policy] = useState<Policy | null>(null);
  const [draft, set_draft] = useState<Policy | null>(null);
  const [input, set_input] = useState("");
  const [result, set_result] = useState("");
  const [busy, set_busy] = useState(false);
  const [stale, set_stale] = useState(false);
  const version = useRef(0);
  const fetching = useRef(false);
  const current = draft ?? policy;

  const load = useCallback(async () => {
    if (fetching.current) return;
    fetching.current = true;
    const id = ++version.current;
    try {
      const data = await api(POOL);
      if (id !== version.current) return;
      set_rows(data.proxies ?? []);
      set_waiting(Array.isArray(data.waiting) ? data.waiting.length : Number(data.waiting) || 0);
      set_policy(data.policy);
      set_stale(false);
    } catch {
      if (id === version.current) set_stale(true);
    } finally {
      if (id === version.current) fetching.current = false;
    }
  }, []);

  useEffect(() => {
    load();
    const timer = window.setInterval(() => { if (!document.hidden) load(); }, 15000);
    return () => {
      window.clearInterval(timer);
      version.current++;
      fetching.current = false;
    };
  }, [load]);

  async function run(action: () => Promise<void>) {
    set_busy(true);
    try {
      await action();
      fetching.current = false;
      await load();
    } catch {
      push(tr("操作失败，请重试"), "error");
    } finally {
      set_busy(false);
    }
  }

  async function read_file(file: File) {
    set_busy(true);
    try {
      const text = await file.text();
      if (!text.trim()) return push(tr("文件为空"), "error");
      set_result("");
      set_input(old => old + (old && !old.endsWith("\n") ? "\n" : "") + text);
    } catch {
      push(tr("读取文件失败"), "error");
    } finally {
      set_busy(false);
    }
  }

  const [query, set_query] = useState("");
  const [protocol, set_protocol] = useState("");
  const [status, set_status] = useState("");
  const [page, set_page] = useState(1);
  const [checking, set_checking] = useState(false);
  const [panel, set_panel] = useState("");
  const [file_mode, set_file_mode] = useState(false);
  const modal = useRef<HTMLDialogElement>(null);
  const colors: Record<string,string> = {健康:"#15803d",空闲:"#2563eb",检测中:"#9333ea",未检测:"#64748b",暂时异常:"#c25d06",已失效:"#dc2626"};
  const layout = {display:"flex", alignItems:"center", flexWrap:"wrap" as const, gap:10};
  function state(p: Proxy) {
    if (checking) return "检测中";
    if (!p.checkedAt) return "未检测";
    if (p.healthy) return p.accounts.length ? "健康" : "空闲";
    return p.failures >= (policy?.threshold ?? 3) ? "已失效" : "暂时异常";
  }
  function open_panel(name: string) {
    set_panel(name);
    set_draft(policy);
    modal.current?.showModal();
  }
  function batch(preview: boolean) {
    run(async () => {
      const data = await api(POOL + (preview ? "?action=preview" : ""), {method:preview ? "PUT" : "POST", body:JSON.stringify({urls:[input]})});
      const lines = (data.errors ?? []).map((e: {line:number;message:string}) => `${tr("行")} ${e.line}: ${tr(failure_reason(e.message))}`);
      set_result([`${tr(preview ? "可导入" : "新增")} ${data.added} · ${tr("重复")} ${data.duplicates} · ${tr("失败")} ${data.failed}`, ...lines].join("\n"));
      if (!preview && !data.failed) set_input("");
    });
  }
  function act(action: string) {
    set_checking(action === "check");
    run(async () => {
      await api(`${POOL}?action=${action}`, {method:"PUT",body:action === "policy" ? JSON.stringify(draft) : undefined});
      if (action === "policy") modal.current?.close();
      push(tr(action === "check" ? "检测完成" : action === "rebalance" ? "已重新均衡" : action === "assign" ? "已执行分配" : "策略已保存"), "success");
    }).finally(() => set_checking(false));
  }
  const filtered = rows.filter(p => endpoint(p.url).toLowerCase().includes(query.toLowerCase().trim()) && (!protocol || endpoint(p.url).startsWith(protocol+":")) && (!status || state(p) === status));
  const pages = Math.max(1,Math.ceil(filtered.length / 20));
  const shown = Math.min(page,pages);
  const stats = {代理总数:rows.length,健康代理:rows.filter(p=>p.healthy).length,异常代理:rows.filter(p=>p.checkedAt&&!p.healthy).length,空闲代理:rows.filter(p=>p.healthy&&!p.accounts.length).length};
  return <div style={{display:"grid",gap:14,gridTemplateColumns:"minmax(0,1fr)"}}>
    <div style={layout}><strong style={{marginRight:"auto"}}>{tr("代理池管理")}</strong>
      <button className="btn primary" disabled={busy} onClick={()=>open_panel("批量导入")}>{tr("批量导入")}</button>
      <button className="btn" disabled={busy||!policy} onClick={()=>open_panel("调度策略")}>{tr("调度策略")}</button>
    </div>
    <div style={{display:"grid",gap:12,gridTemplateColumns:"repeat(auto-fit,minmax(min(135px,100%),1fr))"}}>
      {Object.entries(stats).map(([key,value],i)=><div key={key} className="card"><div className="card-body">{tr(key)}<strong style={{display:"block",fontSize:26,color:["inherit",colors.健康,colors.暂时异常,colors.空闲][i]}}>{policy?value:"—"}</strong></div></div>)}
    </div>
    <div className="card"><div className="card-body" style={layout}>
      {policy && <>{tr(MODES[policy.mode])} · {tr("自动分配")} {tr(policy.enabled?"开启":"关闭")} · {tr("故障替换")} {tr(policy.replace?"开启":"关闭")} · {tr("绑定账号")} {rows.reduce((n,p)=>n+p.accounts.length,0)} · {tr("等待分配")} {waiting}</>}
      <span role="status">{tr(stale?"刷新失败":checking?"检测中":policy?"每15秒刷新":"加载中")}</span>
    </div></div>
    <div className="card" style={{minWidth:0}}>
      <div className="card-body" style={layout}>
        <input type="search" className="form-input" style={{flex:"1 1 160px"}} placeholder={tr("搜索代理地址")} aria-label={tr("搜索代理地址")} value={query} onChange={e=>{set_query(e.target.value);set_page(1)}}/>
        <select className="form-input" style={{width:"auto"}} aria-label={tr("状态")} value={status} onChange={e=>{set_status(e.target.value);set_page(1)}}><option value="">{tr("全部状态")}</option>{Object.keys(colors).map(k=><option key={k} value={k}>{tr(k)}</option>)}</select>
        <select className="form-input" style={{width:"auto"}} aria-label={tr("协议")} value={protocol} onChange={e=>{set_protocol(e.target.value);set_page(1)}}><option value="">{tr("全部协议")}</option>{["http","https","socks5"].map(k=><option key={k} value={k}>{k.toUpperCase()}</option>)}</select>
        <button className="btn" disabled={busy} onClick={load}>{tr("刷新")}</button>
        <button className="btn" disabled={busy||!rows.length} onClick={()=>act("check")}>{tr(checking?"检测中":"全部检测")}</button>
        <button className="btn primary" disabled={busy||!policy?.enabled} onClick={()=>act("assign")}>{tr("立即分配")}</button>
        <button className="btn" disabled={busy||!policy?.enabled} onClick={()=>act("rebalance")}>{tr("重新均衡")}</button>
      </div>
      <div className="table-wrap" style={{overflowX:"auto"}}><table className="table"><thead><tr>{["代理地址","协议","状态","延迟","失败次数","最近检测","绑定账号","操作"].map(k=><th key={k}>{tr(k)}</th>)}</tr></thead><tbody>
        {!filtered.length && <tr><td colSpan={8} className="empty">{tr(stale?"刷新失败":policy?"暂无匹配代理":"加载中")}</td></tr>}
        {filtered.slice((shown-1)*20,shown*20).map(p=>{
          const [scheme,host] = endpoint(p.url).split("://");
          const label=state(p);
          return <tr key={p.id}><td>{host||"—"}</td><td>{host?scheme.toUpperCase():"—"}</td><td style={{color:colors[label],whiteSpace:"nowrap"}}>● {tr(label)}</td><td>{p.healthy?`${p.latencyMs} ms`:"—"}</td><td>{p.failures}</td><td>{p.checkedAt?new Date(p.checkedAt).toLocaleString():"—"}</td>
            <td><details><summary style={{cursor:"pointer"}}>{p.accounts.length}/{policy?.mode==="round_robin"?"∞":policy?.mode==="exclusive"?1:policy?.capacity}</summary>{p.accounts.map(id=><div key={id}>{id}</div>)}</details></td>
            <td><button className="btn btn-sm danger" disabled={busy||!p.id} onClick={()=>{if(confirm(`${tr("确认删除代理")} ${host}?`)) run(async()=>{await api(`${POOL}?id=${encodeURIComponent(p.id)}`,{method:"DELETE"})})}}>{tr("删除")}</button></td></tr>;
        })}
      </tbody></table></div>
      <div className="card-body" style={layout}><span style={{marginRight:"auto"}}>{tr("匹配数量")} {filtered.length} · {tr("每页20条")}</span><button className="btn" disabled={shown===1} onClick={()=>set_page(shown-1)}>{tr("上一页")}</button>{shown}/{pages}<button className="btn" disabled={shown===pages} onClick={()=>set_page(shown+1)}>{tr("下一页")}</button></div>
    </div>
    <dialog ref={modal} aria-label={tr(panel)} onCancel={e=>{if(busy)e.preventDefault()}} onClose={()=>{set_draft(null);set_result("");set_input("");set_file_mode(false)}} style={{width:"min(520px,94vw)",margin:"auto",border:0,borderRadius:14,padding:0,color:"inherit",maxHeight:"90vh"}}>
      <div className="card"><div className="card-head">{tr(panel)}</div>
      <form className="card-body" style={{display:"grid",gap:14}} onSubmit={e=>{e.preventDefault();if(!busy) panel==="批量导入"?batch(false):act("policy")}}>
        {panel==="批量导入" ? <>
          <div style={layout}>{[false,true].map(f=><button type="button" key={String(f)} className={file_mode===f?"btn primary":"btn"} onClick={()=>set_file_mode(f)}>{tr(f?"文件导入":"文本粘贴")}</button>)}</div>
          {file_mode && <label className="btn">{tr("选择文本文件")}<input hidden type="file" accept=".txt,text/plain" disabled={busy} onChange={e=>{const f=e.target.files?.[0];e.target.value="";if(f)read_file(f)}}/></label>}
          <textarea className="form-input" rows={7} disabled={busy} value={input} autoComplete="off" spellCheck={false} placeholder={tr("每行一个代理地址")} onChange={e=>{set_input(e.target.value);set_result("")}}/>
          <details><summary>{tr("支持格式")}</summary><code>host:port<br/>host:port:user:pass<br/>http://user:pass@host:port<br/>https://host:port<br/>socks5://host:port</code></details>
          <div role="status" style={{whiteSpace:"pre-line",maxHeight:135,overflow:"auto"}}>{result}</div>
        </> : current && <>
          <label style={layout}>{tr("分配模式")}<select className="form-input" value={current.mode} disabled={busy} onChange={e=>set_draft({...current,mode:e.target.value as Policy["mode"],capacity:current.capacity>0?current.capacity:1})}>{Object.entries(MODES).map(([mode,label])=><option key={mode} value={mode}>{tr(label)}</option>)}</select></label>
          <small>{tr(current.mode==="round_robin"?"绑定数量不限，保留手动绑定":"选择自动轮询可不限量共享代理")}</small>
          {(Object.keys(FLAGS) as (keyof typeof FLAGS)[]).map(k=><label key={k} style={layout}>{tr(FLAGS[k])}<input style={{marginLeft:"auto"}} type="checkbox" checked={current[k]} disabled={busy} onChange={e=>set_draft({...current,[k]:e.target.checked})}/></label>)}
          {LIMIT_KEYS.filter(k=>k!=="capacity"||current.mode==="shared").map(k=><label key={k} style={layout}>{tr(LIMITS[k])}<input className="form-input" style={{marginLeft:"auto",width:110}} type="number" required min={k==="interval"?10:1} max={k==="interval"?86400:undefined} disabled={busy} value={Number.isNaN(current[k])?"":current[k]} onChange={e=>set_draft({...current,[k]:e.target.valueAsNumber})}/></label>)}
        </>}
        <div style={{...layout,justifyContent:"flex-end"}}><button type="button" className="btn" disabled={busy} onClick={()=>modal.current?.close()}>{tr("取消")}</button>
          {panel==="批量导入" && <button className="btn" type="button" disabled={busy||!input.trim()} onClick={()=>batch(true)}>{tr("预览")}</button>}
          <button className="btn primary" disabled={busy||(panel==="批量导入"&&!input.trim())}>{tr(panel==="批量导入"?"确认导入":"保存策略")}</button></div>
      </form></div>
    </dialog>
  </div>;
}
