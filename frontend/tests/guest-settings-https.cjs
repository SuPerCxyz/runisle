// Opt-in browser phases on one private disposable tenant. No direct mutations outside the UI.
const assert = require("node:assert/strict");
const fs = require("node:fs");
const {resolve} = require("node:path");
const {randomBytes, X509Certificate, createHash} = require("node:crypto");
const dist = resolve(process.env.RUNISLE_UI_DIST || __dirname+"/../dist");
const {chromium, expect} = require("@playwright/test");
// Pin the private candidate manifest separately before opening the browser.
const https=require("node:https");
const dir = process.env.RUNISLE_UI_DISPOSABLE_FIXTURE;
const evidence = process.env.RUNISLE_UI_SHOTS;
const origin = "https://127.0.0.1:18971", api = "/api/v1", boxes = api+"/sandboxes";
const run = randomBytes(6).toString("hex");
const btn = (p,name)=>p.getByRole("button",{name,exact:true});
const dialog = p=>p.getByRole("dialog");
const check = (p,name)=>p.getByRole("checkbox",{name,exact:true});

const path = value=>new URL(value.url()).pathname;
const hash = data=>createHash("sha256").update(data).digest("hex");
const owned=new Set(), previous=new Set(), keys=new Set(), workspaces=new Set();
let attached,accepting,browser,stage="setup",violation=false,project,template,planned,pip,policies;
// Run each phase separately. Check guest effects via MCP before proceeding.
// grant → create → [pause → resume] → narrow → revise → revoke → plan → removefile → cleanup
const phase=process.argv[2];
const personal=require.main!==module;
let ownerHash, repository=false;
const repositoryAPI=api+"/me/repository-access";
const offline={mode:"disabled",allow:[],deny:[]};
const business={mode:"business",allow:[],deny:[]};
const projectProfileName="Project allowlist";
const sandboxProfileName="Sandbox allowlist";
const narrowProfileName="Sandbox narrow";
const card=(p,title)=>p.getByText(title,{exact:true}).locator('xpath=ancestor::*[@data-slot="card"][1]');
const area=p=>card(p,"配置文件与出站网络");
function save(name,value){fs.writeFileSync(evidence+"/"+name,JSON.stringify(value)+"\n",{flag:"wx",mode:0o600})}
function load(name){return JSON.parse(fs.readFileSync(secure(evidence+"/"+name),"utf8"))}
function configs(revised){
  return [{path:".pip/pip.conf",content:pip},{path:".config/runisle/sample.json",content:JSON.stringify({sample:revised?2:1})+"\n"}];
}
const infos=files=>files.map(f=>({path:f.path,size_bytes:Buffer.byteLength(f.content),sha256:hash(f.content)}));
function expectWrite(role,method,p,body){assert(!planned);planned={role,method,p,body}}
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
    assert(m==="GET"&&(/^\/assets\/[\w.-]+\.(js|css)$/.test(p)||p==="/sandboxes"||p==="/login"||p==="/lifecycle"||p==="/network-policies"||p==="/image-catalog"||(p.startsWith("/sandboxes/")&&owned.has(p.slice("/sandboxes/".length)))));
    return r.continue();
  }
  assert(h["x-runisle-console"]==="1");
  if(role==="password"){
    assert(personal&&!h.authorization);
    if(p!==api+"/auth/session"&&p!==api+"/auth/login")assert(h["x-csrf-token"]);
    if(m==="POST"&&[api+"/auth/login",api+"/auth/logout"].includes(p))return r.continue();
  }else assert(!h.cookie&&!h["x-csrf-token"]&&(p===api+"/auth/session"||h.authorization));
  if(m==="GET"){
    if(repository && p===repositoryAPI && !url.search)return r.continue();
    const match=p.match(/^\/api\/v1\/sandboxes\/([\w-]+)(?:\/(readiness|events|snapshots|settings|network))?$/);
    if(match&&accepting)await accepting;
    if(p.startsWith(api+"/workspaces/")&&attached)await attached;
    if(match)assert(owned.has(match[1]));
    else if(p===api+"/sandbox-artifacts")assert(owned.has(url.searchParams.get("sandbox_id"))||role==="member"&&!url.searchParams.has("sandbox_id"));
    else assert(/^\/api\/v1\/(auth\/session|me|me\/guest-settings|tenants\/[\w-]+|operations\/[\w-]+|projects|sandboxes|runtime-providers|image-catalog|vm-images)$/.test(p)||
      p===api+"/outbound-policies"||p.startsWith(api+"/outbound-policies/")||
      p===api+"/projects/"+project+"/access"||p===api+"/projects/"+project+"/outbound"||workspaces.has(p));
    return r.continue();
  }
  assert(!violation && h["idempotency-key"]&&!keys.has(h["idempotency-key"]));
  keys.add(h["idempotency-key"]);
  if(p===api+"/vm-images/recommend"){
    assert(phase==="create"||phase==="plan");
    const data=req.postDataJSON();
    assert(role==="member"&&m==="POST"&&data.project_id===project&&(!data.template_revision_id||data.template_revision_id===template));
  }else{
    assert(planned && role===planned.role && m===planned.method && p===planned.p);
    if(repository && (p===repositoryAPI||p.startsWith(repositoryAPI+"/"))){
      assert(!url.search && ["member","password"].includes(role));
      if(m==="POST")assert(p===repositoryAPI && !h["if-match"]);
      else assert(["PATCH","DELETE"].includes(m) && /^"\d+"$/.test(h["if-match"]));
    }else if(p!==boxes&&!(m==="POST"&&p===api+"/outbound-policies"))assert(/^"\d+"$/.test(h["if-match"]));
    if(typeof planned.body==="function")assert(planned.body(req.postDataJSON(),h));
    else if(planned.body!==undefined)assert.deepEqual(req.postDataJSON(),planned.body);
    else assert(!req.postData());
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
  await context.route("**/*",r=>guard(r,role).catch(e=>{violation=true;console.log("blocked",String(e.stack).match(/(?:guest-settings|personal-settings|repository-access)-https.cjs:\d+/)?.[0]);return r.abort()}));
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
  assert(res.ok()&&hash(await res.body())===hash(fs.readFileSync(resolve(dist,"index.html"))));
  if(role==="password"){
    await page.locator('input[name="username"]').fill(read("username"));
    await page.locator('input[name="current"]').fill(read("password"));
  }else{
    await btn(page,"使用 API Key 登录").click();
    await page.locator('input[name="key"]').fill(read(role+"-token"));
  }
  const [actor,list,projects,providers]=await Promise.all([
    receipt(page,role==="password"?"POST":"GET",api+(role==="password"?"/auth/login":"/me"),()=>btn(page,"登录").click()),
    page.waitForResponse(r=>path(r)===boxes).then(r=>r.json()),
    page.waitForResponse(r=>path(r)===api+"/projects").then(r=>r.json()),
    page.waitForResponse(r=>path(r)===api+"/runtime-providers").then(r=>r.json()),
  ]);
  assert(actor.role===(role==="admin"?"admin":"member")&&actor.user_id&&actor.tenant_id);
  if(personal){
    const identity=hash(actor.user_id+"|"+actor.tenant_id);
    if(!ownerHash){assert(phase===(repository?"enroll":"profile")&&role==="member");ownerHash=identity;save("member.json",{identity,tenant:hash(actor.tenant_id)});}
    assert(hash(actor.tenant_id)===load("member.json").tenant);
    assert((role==="password"||role==="member")===(ownerHash===identity));
  }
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
  await locator.screenshot({animations:"disabled",path:evidence+"/settings-"+phase+"-"+name+".png",mask:[locator.locator("code, textarea, input")],maskColor:"#94a3b8"});
}
async function select(page,locator,name){
  await locator.click();await page.getByRole("option",{name,exact:true}).click();
}
async function state(page,id,want){
  assert(owned.has(id));
  const main=page.locator("main");
  await main.getByText("平台状态",{exact:true}).locator("..").locator('[title="'+want+'"]').waitFor({timeout:150000});
  const data=await receipt(page,"GET",boxes+"/"+id,()=>btn(main,"刷新").click());
  for(const workspace of data.workspace_ids)workspaces.add(api+"/workspaces/"+workspace);
  assert(data.template_revision_id===template);
  assert(data.state===want&&data.project_id===project&&data.sandbox_id===id&&(personal||data.runtime_budget.inactivity_policy_enabled));
  const b=data.runtime_budget;
  mark(want,{shutdown:b.idle_shutdown_seconds,delete:b.idle_delete_seconds});
  if(want==="RUNNING")assert(data.guest_agent_ready);
  return b;
}
async function main(suite){
  repository=suite?.kind==="repository";
  assert(!process.env.PWDEBUG&&!process.env.DEBUG);
  assert(process.env.HOME?.startsWith("/dev/shm/")&&process.env.TMPDIR?.startsWith("/dev/shm/"));
  assert(/^\/tmp\/ri-[\w.-]+\/fixture$/.test(dir));
  assert(resolve(dir,"../ui")===evidence);
  if(personal)assert(suite.phases.includes(phase));
  else assert(["grant","create","pause","resume","narrow","revise","revoke","plan","removefile","cleanup"].includes(phase));
  secure(dir,true);
  secure(evidence,true);
  project=read("project-id");template=read("template-id");
  assert(/^[\w-]+$/.test(project)&&/^vmimg_[\w-]+$/.test(template));
  const cert=new X509Certificate(read("server.crt")),ca=new X509Certificate(read("ca.crt"));
  assert(cert.checkIP("127.0.0.1")&&cert.verify(ca.publicKey));
  const man=fs.readFileSync(secure(dir+"/cand.manifest"),"utf8");
  assert(hash(man)===process.env.RUNISLE_UI_MANIFEST_SHA256);
  const files=man.split("\n").filter(x=>x.includes("  web/"));
  assert(files.length===fs.readdirSync(resolve(dist,"assets")).length+1);
  for(const entry of files){
    const [digest,target]=entry.split("  web/");
    assert(/^(index\.html|assets\/[\w-]+\.(js|css))$/.test(target)&&hash(fs.readFileSync(dist+"/"+target))===digest);
    await new Promise((ok,fail)=>https.get(origin+"/"+(target==="index.html"?"sandboxes":target),{ca:read("ca.crt"),timeout:6000,agent:false},res=>{
      if(res.statusCode!==200||res.socket.getPeerCertificate().fingerprint256!==cert.fingerprint256)return fail(Error());
      const h=createHash("sha256");
      res.on("data",v=>h.update(v)).on("end",()=>h.digest("hex")===digest?ok():fail(Error())).on("error",fail);
    }).on("error",fail).on("timeout",()=>fail(Error())));
  }
  mark("pinned TLS and assets verified",{files:files.length});
  const pin=createHash("sha256").update(cert.publicKey.export({type:"spki",format:"der"})).digest("base64");
  browser=await chromium.launch({args:["--disable-background-networking","--disable-sync","--disable-quic","--no-proxy-server","--disable-breakpad",
    "--ignore-certificate-errors-spki-list="+pin,"--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1"]});
  assert(browser.version()===process.env.RUNISLE_UI_TEST_BROWSER_VERSION);

  mark("private site pinned",{browser:browser.version(),phase});
  let r,pinID;
  if(repository){
    r=fs.readFileSync(secure(dir+"/target.json"));
    assert(hash(r)===process.env.RUNISLE_UI_TARGET_SHA256);
    pinID=hash([project,template,cert.fingerprint256,hash(r),hash(man)].join(":"));
    if(phase!=="enroll")ownerHash=load("member.json").identity;
  }else{
    const cfg=fs.readFileSync(secure(dir+"/pip.conf"));
    r=fs.readFileSync(secure(dir+(personal?"/gitconfig":"/rules.json")));
    assert(hash(cfg)===process.env.RUNISLE_UI_PIP_SHA256 && hash(r)===(personal?process.env.RUNISLE_UI_GITCONFIG_SHA256:process.env.RUNISLE_UI_RULES_SHA256));
    pip=cfg.toString("utf8");
    assert(pip.length>0&&!pip.includes("\r")&&!pip.includes("\0")&&hash(pip)===hash(cfg));
    if(!personal){
      policies=JSON.parse(r);
      for(const x of ["project","sandbox"])assert(policies[x].mode==="allowlist"&&policies[x].allow.length);
    }else if(phase!=="profile")ownerHash=load("member.json").identity;
    pinID=hash([project,template,cert.fingerprint256,hash(cfg),hash(r)].join(":"));
  }
  if(phase===(repository?"enroll":personal?"profile":"grant"))save("binding.json",{pinID});
  else assert.equal(load("binding.json").pinID,pinID);
  for(const x of ["create","plan"])if(fs.existsSync(evidence+"/"+x+".json")){
    const ref=load(x+".json");
    assert(ref.project_id===project&&ref.template_revision_id===template&&/^sandbox_[\w-]+$/.test(ref.sandbox_id));
    owned.add(ref.sandbox_id);
  }
  save(phase+".started",{at:new Date().toISOString()});
  if(personal){
    await suite.run({phase,api,boxes,project,template,pip,git:repository?undefined:r.toString("utf8"),targets:repository?JSON.parse(r):undefined,owned,previous,origin,secure,
      login,logout,mark,save,load,hash,read,btn,dialog,area,expectWrite,receipt,state,openOwned,capture,create,power});
  }else await execute();
  assert(!violation&&!planned);
  save(phase+".ok",{at:new Date().toISOString()});
  mark("passed",{phase});
}
async function create(session,usePlan,custom){
  const {page,projectName}=session;
  const d=dialog(page),name="net-"+run+(usePlan?"-plan":"-default");
  const trigger=usePlan?"按任务匹配镜像":"新建沙箱";
  const submit=usePlan?"使用计划创建沙箱":"新建沙箱";
  await page.locator('main a[href="/image-catalog?view=vm"]').first().click();
  await btn(page,"按任务匹配镜像").click();
  await d.getByLabel("沙箱名称").fill(name);
  await select(page,d.getByRole("combobox").first(),projectName);
  await d.getByLabel("任务描述").fill("验证本地配置读取");
  let result=await receipt(page,"POST",api+"/vm-images/recommend",()=>btn(d,"匹配镜像").click());
  if(result.template_revision_id!==template){
    assert(result.candidates.some(c=>c.template_revision_id===template));
    result=await receipt(page,"POST",api+"/vm-images/recommend",()=>btn(d.getByText(template,{exact:true}).locator(".."),"选择此修订").click());
  }
  assert(result.status==="resolved"&&result.plan_id&&result.template_revision_id===template);
  const renderedPlan=await d.getByText(result.plan_id,{exact:true}).innerText();
  assert(renderedPlan===result.plan_id);
  mark("approved revision and visible plan",{direct:usePlan});
  if(!usePlan){
    await btn(d,"取消").click();
    await d.waitFor({state:"hidden"});
    await page.locator('a[href="/sandboxes"]').first().click();
    await btn(page,trigger).click();
    await d.getByLabel("沙箱名称").fill(name);
    await select(page,d.getByRole("combobox").first(),projectName);
    await d.getByLabel("固定环境计划 ID（可选）").fill(renderedPlan);
  }else await page.setViewportSize({width:390,height:844});
  await d.getByRole("button",{name:/配置文件与出站网络/}).click();
  const extra=custom?await custom(d):await configureNetwork(page,d,usePlan);
  await expect(btn(d,submit)).toBeEnabled();
  assert(await d.evaluate(e=>e.scrollWidth<=e.clientWidth+1));
  expectWrite("member","POST",boxes,{name,project_id:project,plan_id:renderedPlan,...extra});
  accepting=receipt(page,"POST",boxes,()=>btn(d,submit).click()).then(op=>{
    const id=op.resource_id;
    assert(/^sandbox_[\w-]+$/.test(id)&&!owned.has(id)&&!previous.has(id));
    owned.add(id);
    save(phase+".json",{sandbox_id:id,project_id:project,template_revision_id:template});
    mark("created",{direct:usePlan});
    return id;
  });
  const id=await accepting;
  accepting=undefined;
  await page.waitForURL(origin+"/sandboxes/"+id);
  await state(page,id,"RUNNING");
  if(custom)return id;
  await verifySettings(page,id,false,!usePlan);
  await capture(area(page),usePlan?"mobile":"applied");
  await verifyNetwork(page,id,usePlan?"disabled":"restricted");
  return id;
}
async function configureNetwork(page,d,usePlan){
  const files=configs(false);
  await btn(d,"添加 pip.conf").click();
  await expect(d.getByLabel("配置路径 1")).toHaveValue(".pip/pip.conf");
  await d.getByLabel("配置内容 1").fill(pip);
  await btn(d,"添加配置文件").click();
  await d.getByLabel("配置路径 2").fill(files[1].path);
  await d.getByLabel("配置内容 2").fill(files[1].content);
  if(usePlan){
    await expect(d.getByLabel("出站配置")).toContainText("断网");
    return {home_files:files,outbound_policy_id:"outpol_offline"};
  }
  await select(page,d.getByLabel("出站配置"),sandboxProfileName+" · 仅白名单");
  await expect(d).toContainText("项目授权上限");
  return {home_files:files,outbound_policy_id:load("granted.json").sandboxPolicyId};
}
async function fillRules(page,policy){
  const d=dialog(page);
  for(const key of ["allow","deny"]){
    const title=key==="allow"?"白名单":"黑名单";
    for(const [i,r] of policy[key].entries()){
      const label=title+" "+(i+1)+" ";
      await btn(d,"添加"+title).click();
      if(r.protocol!=="tcp")await select(page,d.getByLabel(label+"协议"),r.protocol.toUpperCase());
      await d.getByLabel(label+"目标").fill(r.target);
      if(r.protocol!=="icmp")await d.getByLabel(label+"端口").fill(String(r.port));
    }
  }
}
async function createProfile(session,name,policy){
  const {page}=session, d=dialog(page);
  await btn(page,"新增出站配置").click();
  await d.getByLabel("配置名称").fill(name);
  await select(page,d.getByLabel("出站模式"),"仅白名单");
  await fillRules(page,policy);
  expectWrite("admin","POST",api+"/outbound-policies",{name,description:"",outbound:policy});
  const created=await receipt(page,"POST",api+"/outbound-policies",()=>btn(d,"新增出站配置").click());
  await d.waitFor({state:"hidden"});
  assert(created.outbound_policy_id&&created.name===name&&created.scope==="shared"&&!created.built_in);
  return created.outbound_policy_id;
}
async function grant(session,revoke){
  const {page,projectName}=session;
  await page.locator('a[href="/network-policies"]').first().click();
  let profileIds=null;
  if(!revoke){
    profileIds={
      projectPolicyId:await createProfile(session,projectProfileName,policies.project),
      sandboxPolicyId:await createProfile(session,sandboxProfileName,policies.sandbox),
      narrowPolicyId:await createProfile(session,narrowProfileName,narrower()),
    };
  }
  const path=api+"/projects/"+project+"/outbound";
  const value=await receipt(page,"GET",path,()=>select(page,page.getByLabel("授权项目"),projectName));
  assert(value.can_manage&&value.enabled);
  if(!revoke){
    assert.deepEqual(value.outbound,business);
    assert.equal(value.outbound_policy_id,"outpol_public");
    assert(!value.affected_count);
  }else{
    assert.deepEqual(value.outbound,policies.project);
    assert.equal(value.outbound_policy_id,load("granted.json").projectPolicyId);
    assert(value.affected_count===1&&value.version===load("granted.json").version);
  }
  const d=dialog(page);
  const label=revoke?"撤销授权":"保存项目授权";
  await btn(page,revoke?label:"编辑授权").click();
  if(!revoke)await select(page,d.getByLabel("出站配置"),projectProfileName+" · 仅白名单");
  if(revoke)await expect(d).toContainText("影响沙箱 1");
  await expect(btn(d,label)).toBeDisabled();
  await d.getByRole("checkbox").click();
  const targetId=revoke?"outpol_offline":profileIds.projectPolicyId;
  const data={enabled:!revoke,outbound_policy_id:targetId};
  expectWrite("admin","PUT",path,data);
  const changed=await receipt(page,"PUT",path,()=>btn(d,label).click());
  assert(changed.enabled===data.enabled&&changed.version===value.version+1);
  assert.deepEqual(changed.outbound,revoke?offline:policies.project);
  assert.equal(changed.outbound_policy_id,targetId);
  await expect(btn(page,revoke?"新增授权":"编辑授权")).toBeVisible();
  save(revoke?"revoked.json":"granted.json",revoke?{version:changed.version}:{version:changed.version,...profileIds});
  mark("project policy changed",{revoke,affected:changed.affected_count,pending:changed.pending_count});
}

async function verifyNetwork(page,id,want){
  const current=await receipt(page,"GET",boxes+"/"+id+"/network",()=>
    page.locator("main").getByRole("link",{name:"查看网络策略",exact:true}).click());
  assert.equal(current.mode,want);
  await expect(page.locator("main")).toContainText(want==="restricted"?"受项目及沙箱规则约束":"禁止访问外部网络");
  mark("network observed",{mode:current.mode,generation:current.applied_generation});
}
function narrower(){
  const policy=policies.sandbox;
  return {...policy,allow:policy.allow.filter(r=>r.protocol!=="udp")};
}
async function verifySettings(page,id,revised,nic){
  const files=configs(revised);
  const panel=area(page);
  await expect(panel).toContainText("已应用",{timeout:90000});
  await expect(panel).not.toContainText("[global]");
  const live=await receipt(page,"GET",boxes+"/"+id+"/settings",async()=>{});
  assert(live.supported&&live.can_manage&&!live.can_edit_files&&live.applied_state==="applied");
  assert(live.nic_enabled===nic);
  assert.deepEqual(live.outbound,nic?(revised?narrower():policies.sandbox):offline);
  for(const f of infos(files)){
    assert.deepEqual(live.home_files.find(x=>x.path===f.path),f);
    await expect(panel).toContainText(f.sha256);
  }
  assert.equal(live.home_files.length,files.length);
  mark("metadata verified",{revised,nic,files:files.length,pip_bytes:Buffer.byteLength(pip)});
}
async function openOwned(session,id){
  assert(owned.has(id));
  const row=session.list.items.find(it=>it.sandbox_id===id);
  assert(row&&row.project_id===project&&row.template_revision_id===template);
  await session.page.locator('main a[href="/sandboxes/'+id+'"]').first().click();
  await session.page.waitForURL(origin+"/sandboxes/"+id);
}
async function power(page,id,action,role){
  const label={start:"启动沙箱",stop:"停止沙箱",remove:"删除沙箱"}[action];
  const method=action==="remove"?"DELETE":"POST";
  const path=boxes+"/"+id+(method==="POST"?"/"+action:"");
  await btn(page.locator("main"),label).click();
  expectWrite(role||(method==="DELETE"?"admin":"member"),method,path,action==="stop"?{save_workspace:false}:action==="start"?{}:undefined);
  await receipt(page,method,path,()=>btn(dialog(page),label).click());
  await state(page,id,{start:"RUNNING",stop:"STOPPED",remove:"DELETED"}[action]);
}
async function revise(session,id){
  const {page}=session;
  await openOwned(session,id);
  await state(page,id,"RUNNING");
  const d=dialog(page),files=configs(true);
  const target=boxes+"/"+id+"/settings";
  if(phase==="narrow"){
    await verifySettings(page,id,false,true);
    const index=policies.sandbox.allow.findIndex(r=>r.protocol==="udp");
    assert(index>=0&&narrower().allow.length===policies.sandbox.allow.length-1);
    const info=load("granted.json");
    await btn(page,"编辑出站规则").click();
    await select(page,d.getByLabel("出站配置"),narrowProfileName+" · 仅白名单");
    expectWrite("member","PATCH",target,{outbound_policy_id:info.narrowPolicyId});
    const restricted=await receipt(page,"PATCH",target,()=>btn(d,"保存出站规则").click());
    assert.deepEqual(restricted.outbound,narrower());
    await expect(area(page)).toContainText("已应用",{timeout:80000});
    mark("user narrowed active grant");
  }
  const check=await receipt(page,"GET",target,async()=>{});
  assert.deepEqual(check.outbound,narrower());
  assert.deepEqual(check.project_outbound,policies.project);
  assert(check.nic_enabled&&check.applied_state==="applied");
  for(const f of infos(configs(false)))assert.deepEqual(check.home_files.find(v=>v.path===f.path),f);
  if(phase==="narrow"){
    await state(page,id,"RUNNING");
    assert(check.project_outbound.allow.some(rule=>rule.protocol==="udp"));
    mark("live policy verified",{project_udp:true,personal_udp:false,files_unchanged:true});
    await capture(area(page),"active");
    await verifyNetwork(page,id,"restricted");
    return;
  }
  await power(page,id,"stop");
  await btn(page,"编辑配置文件").click();
  const first=await d.getByLabel("配置路径 1").inputValue();
  const i=first===files[1].path?1:2;
  await expect(d.getByLabel("配置路径 "+i)).toHaveValue(files[1].path);
  await btn(d,"替换内容").nth(i-1).click();
  await d.getByLabel("配置内容 "+i).fill(files[1].content);
  const retained={path:files[0].path,sha256:hash(pip)};
  expectWrite("member","PATCH",target,{inherit_personal:true,variables:[],exclude_files:[],exclude_variables:[],home_files:i===1?[files[1],retained]:[retained,files[1]]});
  const changed=await receipt(page,"PATCH",target,()=>btn(d,"保存配置文件").click());
  assert(changed.home_files.some(f=>f.sha256===hash(files[1].content)));
  await power(page,id,"start");
  await verifySettings(page,id,true,true);
  await verifyNetwork(page,id,"restricted");
}
async function removeFile(session,id){
  const {page}=session, d=dialog(page);
  const target=boxes+"/"+id+"/settings";
  await openOwned(session,id);
  await state(page,id,"RUNNING");
  await verifySettings(page,id,false,false);
  await power(page,id,"stop");
  await btn(page,"编辑配置文件").click();
  const files=infos(configs(false)), keep=files[1];
  const i=(await d.getByLabel("配置路径 1").inputValue())===files[0].path?1:2;
  await expect(d.getByLabel("配置路径 "+i)).toHaveValue(files[0].path);
  await btn(d,"移除文件 "+i).click();
  await expect(d.getByLabel("配置路径 1")).toHaveValue(keep.path);
  await expect(btn(d,"保存配置文件")).toBeDisabled();
  await d.getByRole("checkbox",{name:/确认移除以下配置.*pip.conf/}).click();
  expectWrite("member","PATCH",target,{inherit_personal:true,variables:[],exclude_files:[],exclude_variables:[],home_files:[{path:keep.path,sha256:keep.sha256}]});
  const changed=await receipt(page,"PATCH",target,()=>btn(d,"保存配置文件").click());
  assert.deepEqual(changed.home_files,[keep]);
  mark("removal confirmed and recorded",{remaining:1});
  await power(page,id,"start");
  await expect(area(page)).toContainText("已应用",{timeout:90000});
  const live=await receipt(page,"GET",target,async()=>{});
  assert(live.applied_state==="applied"&&!live.nic_enabled);
  assert.deepEqual(live.home_files,[keep]);
  await expect(area(page)).not.toContainText("pip.conf");
  await expect(area(page)).toContainText(keep.sha256);
  mark("retained initial sample digest only",{files:1,nic:false});
  await capture(area(page),"applied");
  await verifyNetwork(page,id,"disabled");
}
async function maintenance(session,id){
  const {page,list}=session;
  const initial=list.items.find(it=>it.sandbox_id===id)?.state;
  assert(["RUNNING","STOPPED"].includes(initial));
  await openOwned(session,id);
  await state(page,id,initial);
  if(phase==="resume")assert(initial==="STOPPED"&&load("pause.ok").at);
  if(initial==="RUNNING"){
    await verifySettings(page,id,false,true);
    await power(page,id,"stop");
  }
  const live=await receipt(page,"GET",boxes+"/"+id+"/settings",async()=>{});
  assert(live.supported&&live.can_manage&&live.can_edit_files&&live.enabled);
  assert.deepEqual(live.outbound,policies.sandbox);
  assert.deepEqual(live.project_outbound,policies.project);
  assert(live.home_files.length===2);
  for(const f of infos(configs(false)))assert.deepEqual(live.home_files.find(x=>x.path===f.path),f);
  mark("stopped and retained",{initial,applied:live.applied_state,files:2,unchanged:true});
  if(phase==="pause")return capture(area(page),"retained");
  await power(page,id,"start");
  mark("guest ready",{ready:true});
  await verifySettings(page,id,false,true);
  await capture(area(page),"applied");
  await verifyNetwork(page,id,"restricted");
}
async function permission(owner,id){
  const other=await login("other");
  assert(other.actor.user_id!==owner.user_id&&other.actor.tenant_id===owner.tenant_id);
  const {page,list}=other;
  const visible=list.items.some(row=>row.sandbox_id===id);
  assert(!visible);
  await page.locator('a[href="/network-policies"]').first().click();
  await expect(page.locator("main")).toContainText("运行中的沙箱");
  await expect(page.getByLabel("授权项目")).toHaveCount(0);
  await logout(page);
  mark("non-owner cannot edit",{visible});
}
async function execute(){
  const admin=["grant","revoke","cleanup"].includes(phase);
  const session=await login(admin?"admin":"member");
  const {page,list}=session;
  for(const item of list.items)previous.add(item.sandbox_id);
  const id=owned.values().next().value;
  if(phase==="grant"||phase==="revoke"){
    if(phase==="revoke"){
      assert(load("revise.ok").at&&owned.size===1&&id===load("create.json").sandbox_id);
      const row=list.items.find(x=>x.sandbox_id===id);
      assert(row.state==="RUNNING"&&row.project_id===project&&row.template_revision_id===template);
      mark("online single target confirmed");
    }
    await grant(session,phase==="revoke");
    if(phase==="revoke"){
      await page.locator('a[href="/sandboxes"]').first().click();
      await openOwned(session,id);
      await expect(area(page)).toContainText("项目授权已停用或撤销",{timeout:20000});
      await expect(area(page)).toContainText("离线",{timeout:75000});
      await state(page,id,"RUNNING");
      const v=await receipt(page,"GET",boxes+"/"+id+"/settings",async()=>{});
      assert(!v.enabled&&v.applied_state==="offline"&&v.home_files.length===2);
      for(const f of infos(configs(true)))assert.deepEqual(v.home_files.find(x=>x.path===f.path),f);
      mark("retained two file digests after revocation");
      await capture(area(page),"revoked");
      await verifyNetwork(page,id,"disabled");
    }
  }else if(phase==="create"||phase==="plan"){
    const created=await create(session,phase==="plan");
    if(phase==="create")await permission(session.actor,created);
  }else if(phase==="removefile"){
    assert(load("plan.ok").at&&owned.size===2);
    await removeFile(session,load("plan.json").sandbox_id);
  }else if(phase==="pause"||phase==="resume"){
    assert(load("create.ok").at&&owned.size===1);
    await maintenance(session,id);
  }else if(phase==="narrow"||phase==="revise"){
    assert(load("create.ok").at&&owned.size===1);
    if(phase==="revise")assert(load("narrow.ok").at);
    await revise(session,id);
  }else{
    assert(phase==="cleanup"&&owned.size===2&&load("create.ok").at&&load("plan.ok").at);
    for(const target of owned){
      const row=list.items.find(item=>item.sandbox_id===target);
      assert(row&&row.project_id===project&&row.template_revision_id===template);
      assert(["RUNNING","KILLED","STOPPED","DELETED"].includes(row.state));
    }
    mark("both owned targets verified");
    for(const target of owned){
      if(list.items.find(row=>row.sandbox_id===target)?.state==="DELETED")continue;
      await openOwned(session,target);
      await power(page,target,"remove");
      mark("confirmed deleted",{source:target===id?"create":"plan"});
      await page.getByRole("link",{name:"全部沙箱",exact:true}).click();
    }
  }
  await logout(page);
  mark("logout confirmed");
}
function runSuite(suite){return main(suite).catch(e=>{
  console.error(JSON.stringify({stage,phase,kind:e.name,line:String(e.stack).match(/(?:guest-settings|personal-settings|repository-access)-https.cjs:\d+/)?.[0],violation,owned:owned.size}));
  process.exitCode=1;
}).finally(()=>browser?.close());}
if(require.main===module)runSuite();
else module.exports=runSuite;
