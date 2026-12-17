// Run only with the local, built console. Network interception is mandatory.
const assert = require("node:assert/strict");
const { chromium, expect } = require("@playwright/test");
const { resolve } = require("node:path");
const origin = "https://console.invalid";
const dist = resolve(process.env.RUNISLE_UI_DIST || __dirname+"/../dist");
const api = "/api/v1", sandbox = api+"/sandboxes/test", project = api+"/projects/project";
const offline = { mode:"disabled", allow:[], deny:[] };
const business = { mode:"business", allow:[], deny:[] };
const pip = "[global]\nindex-url = https://mirrors.nju.edu.cn/pypi/web/simple\n";
const file = {path:".pip/pip.conf", content:pip};
const allow = [{protocol:"tcp",target:"index.example",port:443}];
const deny = [{protocol:"icmp",target:"198.51.100.1"}];
const rule = {mode:"allowlist",allow,deny};
const personalRule = {mode:"allowlist",allow:[{protocol:"tcp",target:"web.example",port:443}],deny:[]};
const publicPolicy = {outbound_policy_id:"outpol_public",name:"Public outbound",description:"Default public IPv4 outbound",outbound:business,scope:"shared",built_in:true,version:1,reference_count:0};
const offlinePolicy = {outbound_policy_id:"outpol_offline",name:"Offline",description:"Explicitly offline",outbound:offline,scope:"shared",built_in:true,version:1,reference_count:0};
const allowPolicy = {outbound_policy_id:"outpol_allow",name:"Web allowlist",description:"Only index.example:443 and deny 198.51.100.1",outbound:rule,scope:"shared",built_in:false,owner_id:"admin",version:1,reference_count:0};
const personalPolicy = {outbound_policy_id:"outpol_personal",name:"My web profile",description:"Personal allowlist",outbound:personalRule,scope:"personal",built_in:false,owner_id:"local",version:1,reference_count:0};
let outboundPolicies = [publicPolicy,offlinePolicy,allowPolicy,personalPolicy];
const policyById = id => outboundPolicies.find(p => p.outbound_policy_id === id);
const policyOutbound = id => policyById(id)?.outbound ?? offline;
const asFile = ({path,content})=>({path,size_bytes:Buffer.byteLength(content),sha256:require("node:crypto").createHash("sha256").update(content).digest("hex")});
let grant = {version:0,enabled:true,can_manage:true,outbound_policy_id:"outpol_public",affected_count:0,pending_count:0};
const item = {sandbox_id:"test",state:"RUNNING",project_id:"project",runtime_instance_id:"runtime",provider_kind:"native_firecracker",
  template_revision_id:"native",workspace_ids:[],version:1,hard_expires_at:new Date(Date.now()+86400000).toISOString()};
const settings = {is_owner:true,inherit_personal:true,personal_version:0,applied_personal_version:0,variables:[],exclude_files:[],exclude_variables:[],version:1,applied_state:"applied",outbound_policy_id:"outpol_offline",home_files:[],supported:true,can_manage:true,nic_enabled:true,can_edit_network:true,can_edit_files:false};
let browser, failure, role="admin", creates=0, updates=0, stale=true, conflict=true;
const keys=new Set();
const personal=api+"/me/guest-settings", profile={version:0,enabled:true,home_files:[],variables:[]};
let staleProfile=true;
const git={path:".gitconfig",content:"[init]\n  defaultBranch = main\n",enabled:true};
const language={name:"LANG",value:"C.UTF-8",enabled:true};
const measured={name:language.name,enabled:true,size_bytes:7,sha256:asFile({content:language.value}).sha256};
const btn=(p,name)=>p.getByRole("button",{name,exact:true});
const box=(p,name)=>p.getByRole("checkbox",{name,exact:true});
async function route(r, permittedOrigin=origin) {
  const req=r.request(),url=new URL(req.url()),p=url.pathname;
  const ok=(json,status=200)=>r.fulfill({json,status});
  assert.equal(url.origin,permittedOrigin);
  assert(p!=="/mcp");
  if(p==="/mcp-console")return r.fulfill({path:dist+"/index.html"});
  if(p===api+"/mcp/tools")return ok({protocol_versions:["2025-06-18"]});
  if(req.method()==="GET"){
    if(/^\/assets\/[\w-]+\.(js|css)$/.test(p))return r.fulfill({path:dist+p});
    if(["/network-policies","/sandboxes/test","/sandboxes","/image-catalog"].includes(p))return r.fulfill({path:dist+"/index.html"});
    if(p===api+"/auth/session")return ok({user_id:"local",tenant_id:"tenant",role,username:"local",csrf_token:"local",must_change_password:false,expires_at:new Date(Date.now()+3600000).toISOString()});
    if(p===api+"/tenants/tenant")return ok({name:"Local"});
    if(p===personal)return ok(profile);
    if(p===api+"/projects")return ok({items:[{name:"Local project",state:"active",project_id:"project",project_revision_manifest_id:"rev"},{name:"Other project",state:"active",project_id:"other",project_revision_manifest_id:"different"}]});
    if(p===api+"/projects/other/access")return ok({project_id:"other",state:"active",can_write:true,items:[]});
    if(p===api+"/outbound-policies")return ok({items:outboundPolicies.filter(p => p.scope==="shared"||p.built_in||p.owner_id==="local"),next_cursor:null});
    if(p===api+"/projects/other/outbound")return ok({version:0,enabled:false,can_manage:false,outbound_policy_id:"outpol_public",outbound:business});
    if(p===project+"/access")return ok({project_id:"project",state:"active",can_write:role!=="viewer",items:[]});
    if(p===project+"/outbound")return ok({...grant,can_manage:role==="admin",outbound:policyOutbound(grant.outbound_policy_id)});
    if(p===api+"/runtime-providers")return ok({items:[{template_revision_id:"native",provider_kind:"native_firecracker",supported_idle_actions:["stop"]}]});
    if(p===api+"/image-catalog"||p===api+"/vm-images")return ok({items:[],available:true});
    if(p===api+"/sandboxes")return ok({items:[item],next_cursor:null});
    if(p===api+"/operations/op")return ok({operation_id:"op",state:"succeeded",resource_id:"test"});
    if(p===sandbox)return ok(item);
    if(p===sandbox+"/settings")return ok({...settings,outbound_policy_id:settings.outbound_policy_id,outbound:policyOutbound(settings.outbound_policy_id),enabled:grant.enabled,project_outbound_policy_id:grant.outbound_policy_id,project_outbound:policyOutbound(grant.outbound_policy_id)});
    if(p===sandbox+"/readiness")return ok({desired_state:item.state,supported_power_actions:["start","stop"]});
    if(p===api+"/sandbox-artifacts/usage")return ok({used_bytes:0,reserved_bytes:0,quota_bytes:10737418240});
    if([api+"/sandbox-artifacts",sandbox+"/snapshots",sandbox+"/events"].includes(p))return ok({items:[],next_cursor:null});
    throw Error(p);
  }
  const h=await req.allHeaders(), key=h["idempotency-key"], data=req.postDataJSON();
  assert(key && !keys.has(key) && h["x-csrf-token"]==="local" && h["x-runisle-console"]==="1");
  keys.add(key);
  if(req.method()==="PUT"&&p===personal){
    assert.equal(h["if-match"],JSON.stringify(String(profile.version)));
    ++profile.version;
    if(staleProfile){staleProfile=false;return ok({code:"STALE_VERSION"},409);}
    if(profile.version===2){
      assert.deepEqual(data,{enabled:true,home_files:[git],variables:[language]});
      profile.home_files=[{...asFile(git),enabled:true}];
      profile.variables=[measured];
    }else if(profile.version===3){
      assert.deepEqual(data,{enabled:false,home_files:[{path:git.path,sha256:asFile(git).sha256,enabled:true}],
        variables:[{name:language.name,enabled:false,sha256:measured.sha256}]});
      profile.enabled=false;profile.variables=[{...measured,enabled:false}];
    }else{
      assert.deepEqual(data,{enabled:true,home_files:[],variables:[]});
      Object.assign(profile,data);
    }
    return ok(profile);
  }
  if(req.method()==="PUT"){
    assert.equal(p,project+"/outbound");
    assert.equal(role,"admin");
    assert.equal(h["if-match"],JSON.stringify(String(grant.version)));
    const expected=[true,false,true,false][grant.version];
    assert.equal(data.enabled,expected);
    assert.equal(data.outbound_policy_id,grant.version===3?"outpol_offline":"outpol_allow");
    assert.ok(!("outbound" in data));
    grant={...grant,enabled:data.enabled,outbound_policy_id:data.outbound_policy_id,version:grant.version+1};
    return ok({...grant,outbound:policyOutbound(grant.outbound_policy_id)});
  }
  if(req.method()==="POST"){
    if(p===api+"/vm-images/recommend")return ok({status:"resolved",plan_id:"plan",candidates:[]});
    assert.equal(p,api+"/sandboxes");
    if(creates++===0) assert.deepEqual(data, {name:"test",project_id:"project",template_id:"native",home_files:[file],outbound_policy_id:"outpol_offline"});
    else assert.deepEqual(data, {name:"test",project_id:"project",plan_id:"plan",home_files:[file],outbound_policy_id:"outpol_allow"});
    settings.outbound_policy_id=data.outbound_policy_id;
    settings.home_files=[asFile(file)];
    return ok({operation_id:"op",state:"succeeded",resource_id:"test"},202);
  }
  assert.equal(req.method(),"PATCH");
  assert.equal(p,sandbox+"/settings");
  assert.equal(h["if-match"],JSON.stringify(String(settings.version)));
  if(data.home_files && conflict){conflict=false;return ok({code:"HOME_FILE_CONFLICT"},409);}
  settings.version++;
  if(stale){stale=false;return ok({code:"STALE_VERSION"},409);}
  if(++updates===1){
    assert.deepEqual(data,{outbound_policy_id:"outpol_offline"});
    settings.outbound_policy_id="outpol_offline";
  } else {
    const text={path:"app/settings.json",content:'{"sample":1}'};
    assert.deepEqual(data, {inherit_personal:true,variables:[],exclude_files:[],exclude_variables:[],home_files:updates===2?[{path:file.path,sha256:asFile(file).sha256},text]:[]});
    settings.home_files=updates===2?[asFile(file),asFile(text)]:[];
  }
  return ok({...settings,outbound_policy_id:settings.outbound_policy_id,outbound:policyOutbound(settings.outbound_policy_id),enabled:grant.enabled,project_outbound_policy_id:grant.outbound_policy_id,project_outbound:policyOutbound(grant.outbound_policy_id)});
}
async function main(){
  assert(process.env.HOME?.startsWith("/dev/shm/") && process.env.TMPDIR?.startsWith("/dev/shm/"));
  browser=await chromium.launch({args:["--disable-background-networking","--host-resolver-rules=MAP * ~NOTFOUND"]});
  const page=await browser.newPage({viewport:{width:390,height:844},locale:"zh-CN",serviceWorkers:"block"});
  page.setDefaultTimeout(6500);
  page.on("pageerror",e=>{failure=e});
  await page.route("**/*",r=>route(r).catch(e=>{failure=e;return r.abort()}));
  const main=page.locator("main"), d=page.getByRole("dialog");
  const pick=async(locator,name)=>{await locator.click();await page.getByRole("option",{name,exact:true}).click();};
  const save=async label=>{await btn(d,label).click();await expect(d).toBeHidden();};
  const fits=async locator=>assert(await locator.evaluate(e=>e.scrollWidth<=e.clientWidth+1));
  async function admin(){
    role="admin";await page.goto(origin+"/network-policies");
    await pick(main.getByLabel("授权项目"),"Local project");
  }
  for(const address of ["https://192.168.42.1:18899","https://lab.example:18899","https://127.0.0.1:18899","https://203.0.113.12:18899"]){
    const ctx=await browser.newContext({permissions:["clipboard-read","clipboard-write"],viewport:{width:390,height:844}});
    const view=await ctx.newPage();
    view.setDefaultTimeout(5000);
    await view.route("**/*",r=>route(r,address).catch(e=>{failure=e;return r.abort()}));
    await view.goto(address+"/mcp-console");
    const template=view.locator("main pre code");
    const decoded=JSON.parse(await template.innerText());
    assert.deepEqual(decoded,{type:"http",url:address+"/mcp",headers:{Authorization:"Bearer <你的 API Key>"}});
    await expect(btn(view,"页面访问地址")).toHaveAttribute("aria-pressed","true");
    await expect(btn(view,"本机回环")).toHaveAttribute("aria-pressed","false");
    await expect(btn(view,"局域网 HTTPS")).toHaveCount(0);
    await expect(view.locator("main")).toContainText("CA 证书指纹");
    await btn(view,"复制 JSON 模板").click();
    await expect.poll(()=>view.evaluate(()=>navigator.clipboard.readText())).toBe(await template.innerText());
    await btn(view,"本机回环").click();
    await expect(template).toContainText("127.0.0.1:18898/mcp");
    await expect(btn(view,"本机回环")).toHaveAttribute("aria-pressed","true");
    await fits(view.locator("main"));
    await ctx.close();
  }
  await page.goto(origin+"/sandboxes?view=defaults");
  await btn(main,"编辑个人配置").click();
  await btn(d,"添加环境变量").click();
  const variable=d.getByLabel("变量名 1"), text=d.getByLabel("变量值 1");
  await text.fill(language.value);
  for(const name of ["PATH","HOME","MY_TOKEN","LD_PRELOAD","lower"]){
    await variable.fill(name);await expect(btn(d,"保存个人配置")).toBeDisabled();
  }
  await variable.fill(language.name);
  await btn(d,"保存个人配置").click();
  await btn(d,"刷新版本").click();
  await expect(variable).toHaveCount(0);
  await btn(d,"添加 .gitconfig").click();
  await d.getByLabel("配置内容 1").fill(git.content);
  await btn(d,"添加环境变量").click();
  await variable.fill(language.name);await text.fill(language.value);
  await fits(d);await save("保存个人配置");
  await expect(main).toContainText(measured.sha256);
  await expect(main).not.toContainText(language.value);
  await expect(main).not.toContainText("defaultBranch");
  await btn(main,"编辑个人配置").click();
  await box(d,"启用变量 1").click();await box(d,"启用个人配置").click();
  await save("保存个人配置");
  await expect(main).toContainText("已停用");
  await btn(main,"编辑个人配置").click();
  await box(d,"启用个人配置").click();
  await btn(d,"移除文件 1").click();await btn(d,"移除变量 1").click();
  await expect(btn(d,"保存个人配置")).toBeDisabled();
  await d.getByRole("checkbox",{name:/确认移除以下配置/}).click();
  await save("保存个人配置");
  assert.equal(profile.version,4);
  // Default project policy and new sandbox request both allow public outbound.
  await page.goto(origin+"/sandboxes");
  await btn(main,"新建沙箱").click();
  await d.getByLabel("沙箱名称").fill("default-outbound-check");
  await pick(d.getByRole("combobox").first(),"Local project");
  await pick(d.getByRole("combobox").nth(1),"native");
  await d.getByRole("button",{name:/配置文件与出站网络/}).click();
  await expect(d.getByLabel("出站配置")).toContainText("公网全放行");
  await expect(d).toContainText("允许公网出站（排除黑名单）");
  await expect(d).toContainText("项目授权上限");
  await expect(d).not.toContainText("项目尚未启用");
  await expect(btn(d,"新建沙箱")).toBeEnabled();
  await btn(d,"取消").click();
  await expect(d).toBeHidden();
  await admin();
  await expect(main).toContainText("公网全放行");
  await expect(main).toContainText("允许公网出站（排除黑名单）");
  for(const name of ["编辑授权","停用授权","撤销授权"]) await expect(btn(main,name)).toBeVisible();
  await btn(main,"编辑授权").click();
  await expect(d).toContainText("出站配置");
  await expect(d).toContainText("公网全放行");
  await expect(d).toContainText("允许公网出站（排除黑名单）");
  await expect(btn(d,"添加白名单")).toHaveCount(0);
  await fits(d);
  await pick(d.getByLabel("出站配置"),"Web allowlist · 仅白名单");
  await expect(d).toContainText("index.example");
  await expect(btn(d,"保存项目授权")).toBeDisabled();
  await box(d,"确认启用以上项目授权").click();
  await fits(d);await save("保存项目授权");
  for(const text of ["停用授权","启用授权"]){
    await btn(main,text).click();
    await d.getByRole("checkbox").click();
    await save(text);
  }
  role="member";
  await page.goto(origin+"/network-policies");
  await expect(main).toContainText("运行中的沙箱");
  await expect(main.getByLabel("授权项目")).toHaveCount(0);
  for(const plan of [false,true]){
    if(plan)await page.setViewportSize({width:1440,height:920});
    await page.goto(origin+(plan?"/image-catalog?view=vm":"/sandboxes"));
    await btn(main,plan?"按任务匹配镜像":"新建沙箱").click();
    await d.getByLabel("沙箱名称").fill("test");
    await pick(d.getByRole("combobox").first(),"Local project");
    if(plan){
      await d.getByLabel("任务描述").fill("Example");
      await btn(d,"匹配镜像").click();
    }else await pick(d.getByRole("combobox").nth(1),"native");
    await d.getByRole("button",{name:/配置文件与出站网络/}).click();
    await expect(d.getByLabel("出站配置")).toContainText("Web allowlist");
    await expect(d).not.toContainText("项目尚未启用");
    await btn(d,"添加 pip.conf").click();
    await expect(d.getByLabel("配置路径 1")).toHaveValue(".pip/pip.conf");
    if(!plan){
      await d.getByLabel("配置路径 1").fill("app.txt");
      await d.getByLabel("配置内容 1").fill("local-only");
      await pick(d.getByRole("combobox").first(),"Other project");
      await pick(d.getByRole("combobox").nth(1),"native");
      await d.getByRole("button",{name:/配置文件与出站网络/}).click();
      await expect(d.getByLabel("配置内容 1")).toHaveCount(0);
      await expect(d.getByLabel("出站配置")).toContainText("公网全放行");
      await expect(d).toContainText("项目尚未启用");
      await expect(btn(d,"新建沙箱")).toBeDisabled();
      await pick(d.getByRole("combobox").first(),"Local project");
      await pick(d.getByRole("combobox").nth(1),"native");
      await d.getByRole("button",{name:/配置文件与出站网络/}).click();
      await expect(d.getByLabel("出站配置")).toContainText("Web allowlist");
      await expect(d).not.toContainText("项目尚未启用");
      await btn(d,"添加配置文件").click();
    }
    await d.getByLabel("配置路径 1").fill("../bad.ini");
    await d.getByLabel("配置内容 1").fill(pip);
    await expect(d.getByRole("alert").filter({hasText:"相对路径"})).toBeVisible();
    await d.getByLabel("配置路径 1").fill(plan?"~/.pip/pip.conf":"$HOME/.pip/pip.conf");
    if(plan){
      await pick(d.getByLabel("出站配置"),"公网全放行 · 允许公网出站（排除黑名单）");
      await expect(d).toContainText("项目尚未启用");
      await expect(btn(d,"使用计划创建沙箱")).toBeDisabled();
      await pick(d.getByLabel("出站配置"),"Web allowlist · 仅白名单");
      await expect(d).not.toContainText("项目尚未启用");
    } else {
      await pick(d.getByLabel("出站配置"),"公网全放行 · 允许公网出站（排除黑名单）");
      await expect(d).toContainText("项目尚未启用");
      await expect(btn(d,"新建沙箱")).toBeDisabled();
      await pick(d.getByLabel("出站配置"),"断网");
      await expect(d).not.toContainText("项目尚未启用");
    }
    await fits(d);
    await save(plan?"使用计划创建沙箱":"新建沙箱");
    await page.waitForURL(origin+"/sandboxes/test");
    await expect(main).toContainText(asFile(file).sha256);
    await expect(main).not.toContainText("[global]");
    await expect(btn(main,"编辑配置文件")).toHaveCount(0);
  }
  await btn(main,"编辑出站规则").click();
  await pick(d.getByLabel("出站配置"),"断网");
  await btn(d,"保存出站规则").click();
  await btn(d,"刷新版本").click();
  await expect(d.getByLabel("出站配置")).toContainText("Web allowlist");
  await pick(d.getByLabel("出站配置"),"断网");
  await save("保存出站规则");
  item.state="STOPPED";settings.can_edit_files=true;
  await page.reload();
  await btn(main,"编辑配置文件").click();
  await btn(d,"添加配置文件").click();
  await d.getByLabel("配置路径 2").fill("app/settings.json");
  await d.getByLabel("配置内容 2").fill("{");
  await expect(btn(d,"保存配置文件")).toBeDisabled();
  await d.getByLabel("配置内容 2").fill('{"sample":1}');
  await btn(d,"保存配置文件").click();
  await expect(d).toContainText("HOME_FILE_CONFLICT");
  await expect(d.getByLabel("配置内容 2")).toHaveValue('{"sample":1}');
  assert.equal(settings.home_files.length,1);
  await save("保存配置文件");
  await expect(main).toContainText("app/settings.json");
  await btn(main,"编辑配置文件").click();
  await btn(d,"移除文件 2").click();
  await btn(d,"移除文件 1").click();
  await expect(btn(d,"保存配置文件")).toBeDisabled();
  await d.getByRole("checkbox",{name:/确认移除以下配置/}).click();
  await save("保存配置文件");
  await admin();await btn(main,"撤销授权").click();await d.getByRole("checkbox").click();await save("撤销授权");
  await expect(btn(main,"新增授权")).toBeVisible();
  await btn(main,"新增授权").click();
  await expect(d.getByLabel("出站配置")).toContainText("公网全放行");
  await btn(d,"取消").click();
  await expect(d).toBeHidden();
  settings.is_owner=false;settings.can_edit_files=false;item.is_owner=false;
  await page.goto(origin+"/sandboxes/test");
  await expect(main).toContainText("只有所有者");
  await expect(btn(main,"编辑配置文件")).toHaveCount(0);
  await expect(btn(main,"创建完整快照")).toHaveCount(0);
  await expect(btn(main,"编辑出站规则")).toBeVisible();
  role="viewer";settings.can_manage=false;
  await page.evaluate(()=>{localStorage.setItem("runisle.language","en");localStorage.setItem("runisle.theme","dark")});
  await page.goto(origin+"/sandboxes/test");
  await expect(main).toContainText("Only the owner");
  await expect(btn(main,"Edit outbound rules")).toHaveCount(0);
  assert.equal(creates,2);assert.equal(updates,3);assert.equal(grant.version,4);
  if(failure)throw failure;
  console.log("PASS local",browser.version(),"390/1440 MCP JSON/clipboard, personal defaults, admin-grants, revoke, both-create, pip, offline, stale, retain/remove, file-conflict, switch-project, ceiling, viewer");
}
main().catch(e=>{console.error(failure||e);process.exitCode=1}).finally(()=>browser?.close());
