// Opt-in real-clock test on an isolated loopback tenant. Only new sandboxes
// from this invocation may be changed. The worker owns both deletions.
const assert = require("node:assert/strict");
const fs = require("node:fs");
const {resolve} = require("node:path");
const {randomBytes, X509Certificate, createHash} = require("node:crypto");
const frontend = resolve(__dirname, "..");
const {chromium, expect} = require("@playwright/test");
// The private fixture also supplies a previously exported artifact receipt from
// this account and the candidate manifest. Pin its digest independently.
const https=require("node:https");
const dir = process.env.RUNISLE_UI_DISPOSABLE_FIXTURE;
const evidence = process.env.RUNISLE_UI_SHOTS;
const origin = "https://127.0.0.1:18971", api = "/api/v1", boxes = api+"/sandboxes";
const run = randomBytes(6).toString("hex");
const btn = (p,name)=>p.getByRole("button",{name,exact:true});
const dialog = p=>p.getByRole("dialog");
const check = (p,name)=>p.getByRole("checkbox",{name,exact:true});
const panel = p=>p.getByText("闲置策略",{exact:true}).locator('xpath=ancestor::*[@data-slot="card"][1]');
const path = value=>new URL(value.url()).pathname;
const hash = data=>createHash("sha256").update(data).digest("hex");
const owned=new Set(), previous=new Set(), keys=new Set(), workspaces=new Set();
let attached,accepting,browser,stage="setup",violation=false,project,template,planned,pending,record;
function mark(value,extra={}){stage=value;console.log(JSON.stringify({time:new Date().toISOString(),stage,...extra}))}
function secure(file,folder=false){
  const st=fs.lstatSync(file);
  assert(st.uid===process.getuid()&&!(st.mode&0o077)&&(folder?st.isDirectory():st.isFile()));
  return file;
}
const read=file=>fs.readFileSync(secure(dir+"/"+file),"utf8").trim();
async function guard(r,role){
  const req=r.request(),url=new URL(req.url()),p=url.pathname,m=req.method(),h=await req.allHeaders();
  assert(url.origin===origin&&!req.redirectedFrom()&&!url.username&&!url.password);
  if(!p.startsWith("/api/")){
    assert(m==="GET"&&(/^\/assets\/[\w.-]+\.(js|css)$/.test(p)||p==="/sandboxes"||p==="/login"));
    return r.continue();
  }
  assert(h["x-runisle-console"]==="1"&&!h.cookie&&!h["x-csrf-token"]&&(p===api+"/auth/session"||h.authorization));
  if(m==="GET"){
    const match=p.match(/^\/api\/v1\/sandboxes\/([\w-]+)(?:\/(readiness|events|snapshots|settings))?$/);
    if(match&&accepting)await accepting;
    if(p.startsWith(api+"/workspaces/")&&attached)await attached;
    if(match)assert(owned.has(match[1]));
    else if(p===api+"/sandbox-artifacts")assert(owned.has(url.searchParams.get("sandbox_id"))||role==="member"&&!url.searchParams.has("sandbox_id"));
    else assert(/^\/api\/v1\/(auth\/session|me|me\/guest-settings|tenants\/[\w-]+|operations\/[\w-]+|projects|sandboxes|runtime-providers|image-catalog|vm-images)$/.test(p)||
      p===api+"/projects/"+project+"/access"||p===api+"/projects/"+project+"/outbound"||p===api+"/outbound-policies"||workspaces.has(p));
    return r.continue();
  }
  assert(role==="member"&&h["idempotency-key"]&&!keys.has(h["idempotency-key"]));
  keys.add(h["idempotency-key"]);
  const data=req.postDataJSON();
  if(p===api+"/vm-images/recommend"){
    assert(m==="POST"&&data.project_id===project&&(!data.template_revision_id||data.template_revision_id===template));
  }else if(p===boxes){
    assert(m==="POST"&&pending?.name===data.name&&data.project_id===project&&owned.size<2);
    assert(pending.plan&&data.plan_id===pending.plan&&!data.template_id);
    assert.deepEqual(data.lifecycle_policy,pending.policy);
    pending=undefined;
  }else{
    const [,id,action]=p.match(/^\/api\/v1\/sandboxes\/([\w-]+)\/(lifecycle-policy|start)$/)??[];
    assert(owned.has(id)&&h["if-match"]&&planned?.id===id);
    assert(action==="start"?m==="POST"&&planned.start:m==="PATCH"&&planned.policy);
    if(action==="lifecycle-policy")assert.deepEqual(data,{policy:planned.policy});
    planned=undefined;
  }
  return r.continue();
}
async function receipt(page,method,target,click){
  const [res]=await Promise.all([page.waitForResponse(r=>path(r)===target&&r.request().method()===method),click()]);
  const body=await res.json();
  if(!res.ok())mark("request rejected",{status:res.status,code:/^[A-Z_]+$/.test(body.code)?body.code:"unknown"});
  assert(res.ok()&&!violation);
  return body;
}
async function login(role){
  const context=await browser.newContext({serviceWorkers:"block",locale:"zh-CN",acceptDownloads:false,viewport:{width:1440,height:950}});
  await context.route("**/*",r=>guard(r,role).catch(e=>{violation=true;console.log("blocked",String(e.stack).match(/inactivity-https.cjs:\d+/)?.[0]);return r.abort()}));
  await context.routeWebSocket("**/*",ws=>{violation=true;return ws.close()});
  const page=await context.newPage();
  page.setDefaultTimeout(20000);
  page.on("pageerror",()=>{violation=true});
  page.on("response",res=>{
    const id=path(res).slice(boxes.length+1);
    if(path(res)===boxes+"/"+id&&owned.has(id)&&res.ok())attached=res.json().then(item=>{
      if(item.project_id===project&&item.sandbox_id===id)
        for(const w of item.workspace_ids||[])workspaces.add(api+"/workspaces/"+w);
    }).catch(()=>{});
  });
  const res=await page.goto(origin+"/sandboxes");
  assert(res.ok()&&hash(await res.body())===hash(fs.readFileSync(resolve(frontend,"dist/index.html"))));
  await btn(page,"使用 API Key 登录").click();
  await page.locator('input[name="key"]').fill(read(role+"-token"));
  const [actor,list,projects,providers]=await Promise.all([
    receipt(page,"GET",api+"/me",()=>btn(page,"登录").click()),
    page.waitForResponse(r=>path(r)===boxes).then(r=>r.json()),
    page.waitForResponse(r=>path(r)===api+"/projects").then(r=>r.json()),
    page.waitForResponse(r=>path(r)===api+"/runtime-providers").then(r=>r.json()),
  ]);
  assert(actor.role==="member"&&actor.user_id&&actor.tenant_id);
  const target=projects.items.find(row=>row.project_id===project);
  assert(target&&projects.items.filter(row=>row.name===target.name).length===1);
  assert(!list.next_cursor);
  return {page,actor,list,providers:providers.items,projectName:target.name};
}
async function logout(page){
  await btn(page.locator("header"),"账户菜单").click();
  await page.getByRole("menuitem",{name:"退出登录"}).click();
  await btn(page.getByRole("alertdialog"),"退出登录").click();
  await page.getByText("登录控制台",{exact:true}).waitFor();
  await page.context().close();
  assert(!violation);
}
async function capture(locator,name){
  if(!evidence)return;
  assert(await locator.evaluate(el=>el.scrollWidth<=el.clientWidth+1));
  await locator.screenshot({animations:"disabled",path:evidence+"/idle-"+name+".png",mask:[locator.locator("code")],maskColor:"#94a3b8"});
}
async function select(page,locator,name){
  await locator.click();await page.getByRole("option",{name,exact:true}).click();
}
async function seconds(page,label,value){
  const d=dialog(page);
  const unit=d.getByLabel(label+"单位");
  if(await unit.innerText()!=="秒")await select(page,unit,"秒");
  await d.getByLabel(label+"时长").fill(String(value));
}
async function state(page,id,want){
  assert(owned.has(id));
  const main=page.locator("main");
  await main.getByText("平台状态",{exact:true}).locator("..").locator('[title="'+want+'"]').waitFor({timeout:150000});
  const data=await receipt(page,"GET",boxes+"/"+id,()=>btn(main,"刷新").click());
  for(const workspace of data.workspace_ids)workspaces.add(api+"/workspaces/"+workspace);
  assert(data.template_revision_id===template);
  assert(data.state===want&&data.project_id===project&&data.sandbox_id===id&&data.runtime_budget.inactivity_policy_enabled);
  const b=data.runtime_budget;
  mark(want,{shutdown:b.idle_shutdown_seconds,delete:b.idle_delete_seconds});
  if(want==="RUNNING")assert(data.guest_agent_ready);
  return b;
}
async function save(page,id,policy,fill){
  await btn(page,"编辑闲置策略").click();
  await fill(dialog(page));
  planned={id,policy};
  const result=await receipt(page,"PATCH",boxes+"/"+id+"/lifecycle-policy",()=>btn(dialog(page),"保存闲置策略").click());
  assert(result.sandbox_id===id&&result.project_id===project);
  for(const [key,value] of Object.entries(policy))assert(result.runtime_budget[key]===value);
  await dialog(page).waitFor({state:"hidden"});
  return result.runtime_budget;
}
async function create(session,usePlan){
  const {page,projectName}=session;
  const d=dialog(page),name="idle-"+run+(usePlan?"-plan":"-default");
  const trigger=usePlan?"按任务匹配镜像":"新建沙箱";
  const submit=usePlan?"使用计划创建沙箱":"新建沙箱";
  await page.locator('main a[href="/image-catalog?view=vm"]').first().click();
  await btn(page,"按任务匹配镜像").click();
  await d.getByLabel("沙箱名称").fill(name);
  await select(page,d.getByRole("combobox").first(),projectName);
  await d.getByLabel("任务描述").fill("离线整数计算");
  let result=await receipt(page,"POST",api+"/vm-images/recommend",()=>btn(d,"匹配镜像").click());
  if(result.template_revision_id!==template){
    assert(result.candidates.some(c=>c.template_revision_id===template));
    result=await receipt(page,"POST",api+"/vm-images/recommend",()=>btn(d.getByText(template,{exact:true}).locator(".."),"选择此修订").click());
  }
  assert(result.status==="resolved"&&result.plan_id&&result.template_revision_id===template);
  const renderedPlan=await d.getByText(result.plan_id,{exact:true}).innerText();
  assert(renderedPlan===result.plan_id);
  mark("approved revision and visible plan",{direct:usePlan});
  if(usePlan){
    await check(d,"闲置关机").click();
    await seconds(page,"闲置删除",35);
    pending={name,plan:result.plan_id,policy:{idle_shutdown_seconds:null,idle_delete_seconds:35}};
  }else{
    await btn(d,"取消").click();
    await d.waitFor({state:"hidden"});
    await page.locator('a[href="/sandboxes"]').first().click();
    await btn(page,trigger).click();
    await d.getByLabel("沙箱名称").fill(name);
    await select(page,d.getByRole("combobox").first(),projectName);
    await d.getByLabel("固定环境计划 ID（可选）").fill(renderedPlan);
    await expect(d.getByLabel("闲置关机时长")).toHaveValue("30");
    await expect(d.getByLabel("闲置删除时长")).toHaveValue("72");
    await capture(d.getByText("闲置策略",{exact:true}).locator(".."),"defaults");
    pending={name,plan:renderedPlan};
  }
  const before=owned.size;
  const request=receipt(page,"POST",boxes,()=>btn(d,submit).click());
  accepting=request.then(op=>{
    const id=op.resource_id;
    assert(/^sandbox_[A-Za-z0-9_-]+$/.test(id)&&!previous.has(id)&&!owned.has(id));
    owned.add(id);
    fs.writeSync(record,id+"\n");
    return id;
  });
  const id=await accepting;
  accepting=undefined;
  assert(owned.size===before+1);
  await page.waitForURL(origin+"/sandboxes/"+id);
  const b=await state(page,id,"RUNNING");
  assert(b.can_manage_inactivity);
  assert(b.idle_shutdown_seconds===(usePlan?null:1800)&&b.idle_delete_seconds===(usePlan?35:259200));
  assert(b.last_activity_at&&Date.parse(b.idle_delete_at)-Date.parse(b.last_activity_at)===b.idle_delete_seconds*1000);
  if(usePlan)assert(!b.idle_shutdown_at);
  else assert(Date.parse(b.idle_shutdown_at)-Date.parse(b.last_activity_at)===1800000);
  await expect(btn(page,"删除沙箱")).toHaveCount(0);
  return {id,b};
}
async function permissions(owner,id,role){
  const {page,actor,list}=await login(role);
  assert(actor.user_id!==owner.user_id&&actor.tenant_id===owner.tenant_id);
  const row=list.items.find(x=>x.sandbox_id===id);
  if(row){
    assert(!row.runtime_budget.can_manage_inactivity);
    await page.locator('main a[href="/sandboxes/'+id+'"]').click();
    await expect(panel(page)).toBeVisible();
    await expect(btn(page,"编辑闲置策略")).toHaveCount(0);
    await expect(btn(page,"删除沙箱")).toHaveCount(0);
  }
  mark("non-owner isolated",{role,visible:!!row});
  await logout(page);
}
async function lifecycle(session){
  const {page,actor}=session;
  const {id,b}=await create(session,false);
  await capture(panel(page),"running");
  for(const role of ["other","editor"])await permissions(actor,id,role);
  await page.locator('a[href="/lifecycle"]').first().click();
  const row=page.getByRole("row").filter({has:page.locator('a[href="/sandboxes/'+id+'"]')});
  await expect(row).toContainText("剩余");
  await btn(row,"查看策略").click();
  await page.getByRole("link",{name:"管理此沙箱",exact:true}).click();
  await expect(panel(page)).toContainText("最近有效使用");
  await page.setViewportSize({width:390,height:844});
  const changes={idle_shutdown_seconds:15,idle_delete_seconds:105};
  const result=await save(page,id,changes,async d=>{
    await seconds(page,"闲置关机",15);
    await seconds(page,"闲置删除",15);
    await expect(btn(d,"保存闲置策略")).toBeDisabled();
    await seconds(page,"闲置删除",105);
    await capture(d,"edit-mobile");
  });
  assert(result.last_activity_at===b.last_activity_at);
  const stopped=await state(page,id,"STOPPED");
  assert(stopped.last_activity_at===b.last_activity_at&&stopped.idle_delete_at===result.idle_delete_at&&!stopped.idle_shutdown_at);
  await expect(page.getByText("闲置关机结果",{exact:true})).toBeVisible({timeout:15000});
  await capture(panel(page),"stopped-mobile");
  const updated=await save(page,id,{idle_shutdown_seconds:null},()=>check(dialog(page),"闲置关机").click());
  assert(updated.last_activity_at===b.last_activity_at&&updated.idle_delete_at===result.idle_delete_at);
  await btn(page,"启动沙箱").click();
  planned={id,start:true};
  const op=await receipt(page,"POST",boxes+"/"+id+"/start",()=>btn(dialog(page),"启动沙箱").click());
  assert(op.operation_id);
  const resumed=await state(page,id,"RUNNING");
  assert(Date.parse(resumed.last_activity_at)>Date.parse(stopped.last_activity_at)&&!resumed.idle_shutdown_at);
  assert(Date.parse(resumed.idle_delete_at)-Date.parse(resumed.last_activity_at)===105000);
  await page.setViewportSize({width:1440,height:950});
  const reset=await save(page,id,{idle_shutdown_seconds:1800,idle_delete_seconds:259200},async d=>{
    await btn(d,"闲置关机 · 恢复默认").click();
    await btn(d,"闲置删除 · 恢复默认").click();
  });
  assert(reset.last_activity_at===resumed.last_activity_at);
  await save(page,id,{idle_shutdown_seconds:null,idle_delete_seconds:30},async d=>{
    await check(d,"闲置关机").click();
    await seconds(page,"闲置删除",30);
  });
  const deleted=await state(page,id,"DELETED");
  assert(!deleted.idle_delete_at);
  await expect(page.getByText("闲置删除结果",{exact:true})).toBeVisible({timeout:15000});
  await capture(panel(page),"deleted");
  await page.getByRole("link",{name:"全部沙箱",exact:true}).click();
  mark("plan creation");
  const second=await create(session,true);
  await state(page,second.id,"DELETED");
  await expect(page.getByText("闲置删除结果",{exact:true})).toBeVisible({timeout:15000});
}
async function main(){
  assert(!process.env.PWDEBUG&&!process.env.DEBUG);
  assert(process.env.HOME?.startsWith("/dev/shm/")&&process.env.TMPDIR?.startsWith("/dev/shm/"));
  assert(/^\/tmp\/ri-[\w.-]+\/ui-fixture69$/.test(dir));
  secure(dir,true);
  secure(evidence,true);
  project=read("project-id");template=read("template-id");
  assert(/^[\w-]+$/.test(project)&&/^vmimg_[\w-]+$/.test(template));
  const cert=new X509Certificate(read("server.crt")),ca=new X509Certificate(read("ca.crt"));
  assert(cert.checkIP("127.0.0.1")&&cert.verify(ca.publicKey));
  const man=fs.readFileSync(secure(dir+"/cand.manifest"),"utf8");
  assert(hash(man)===process.env.RUNISLE_UI_MANIFEST_SHA256);
  const files=man.split("\n").filter(x=>x.includes("  web/"));
  assert(files.length===fs.readdirSync(resolve(frontend,"dist/assets")).length+1);
  for(const entry of files){
    const [digest,target]=entry.split("  web/");
    assert(/^(index\.html|assets\/[\w-]+\.(js|css))$/.test(target)&&hash(fs.readFileSync(frontend+"/dist/"+target))===digest);
    await new Promise((ok,fail)=>https.get(origin+"/"+(target==="index.html"?"sandboxes":target),{ca:read("ca.crt"),timeout:6000,agent:false},res=>{
      if(res.statusCode!==200||res.socket.getPeerCertificate().fingerprint256!==cert.fingerprint256)return fail(Error());
      const h=createHash("sha256");
      res.on("data",v=>h.update(v)).on("end",()=>h.digest("hex")===digest?ok():fail(Error())).on("error",fail);
    }).on("error",fail).on("timeout",()=>fail(Error())));
  }
  mark("pinned TLS and 16 assets verified");
  const pin=createHash("sha256").update(cert.publicKey.export({type:"spki",format:"der"})).digest("base64");
  browser=await chromium.launch({args:["--disable-background-networking","--disable-sync","--disable-quic","--no-proxy-server","--disable-breakpad",
    "--ignore-certificate-errors-spki-list="+pin,"--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1"]});
  assert(browser.version()===process.env.RUNISLE_UI_TEST_BROWSER_VERSION);
  record=fs.openSync(evidence+"/owned","wx",0o600);
  mark("isolated login",{browser:browser.version()});
  const session=await login("member");
  session.list.items.forEach(item=>previous.add(item.sandbox_id));
  const prior=session.list.items.filter(item=>item.state==="DELETED"&&!item.runtime_budget?.inactivity_policy_enabled);
  mark("visible to test account",{legacy:prior.length,total:session.list.items.length});
  const expected=JSON.parse(read("expected.json"));
  assert(prior.some(item=>item.sandbox_id===expected.sandbox_id));
  const verifyOld=async()=>{
    const results=await receipt(session.page,"GET",api+"/sandbox-artifacts",()=>session.page.getByRole("link",{name:"我的产物",exact:true}).click());
    assert(results.items.some(row=>row.artifact_id===expected.artifact_id&&row.size_bytes===expected.size_bytes&&row.sha256===expected.sha256));
    await expect(session.page.locator("main")).toContainText(expected.filename);
    await session.page.getByRole("link",{name:"全部沙箱",exact:true}).click();
    mark("legacy policy and prior export preserved");
  };
  await verifyOld();
  mark("approved native option",{offered:session.providers.some(p=>p.template_revision_id===template)});
  await lifecycle(session);
  await session.page.getByRole("link",{name:"全部沙箱",exact:true}).click();
  await verifyOld();
  await logout(session.page);
  assert(owned.size===2&&!violation);
  mark("passed",{created:2,deleted:2});
}
main().catch(e=>{
  console.error(JSON.stringify({stage,kind:e.name,line:String(e.stack).match(/inactivity-https.cjs:\d+/)?.[0],violation,owned:owned.size}));
  process.exitCode=1;
}).finally(async()=>{if(record!==undefined)fs.closeSync(record);await browser?.close()});
