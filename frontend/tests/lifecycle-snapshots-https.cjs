const {singleRows}=require("./single-row.cjs");
// Read-only checks for two MCP-created snapshots from a dedicated disposable fixture.
const assert = require("node:assert/strict");
const fs = require("node:fs");
const {resolve} = require("node:path");
const {X509Certificate, createHash} = require("node:crypto");
const dist = resolve(process.env.RUNISLE_UI_DIST || __dirname+"/../dist");
const {chromium, expect} = require("@playwright/test");
// Pin the private candidate manifest separately before opening the browser.
const https=require("node:https");
const dir = process.env.RUNISLE_UI_DISPOSABLE_FIXTURE;
const evidence = process.env.RUNISLE_UI_SHOTS;
const origin = "https://127.0.0.1:18971", api = "/api/v1", boxes = api+"/sandboxes";
const hash=data=>createHash("sha256").update(data).digest("hex");
let browser, stage="setup", violation=false;
const btn=(page,name)=>page.getByRole("button",{name,exact:true});
const history=api+"/sandbox-snapshots";
const listOnly=process.argv.includes("--sandbox-list");
const entry=listOnly?"/sandboxes":"/snapshots";
const owned=new Set();
function mark(value,extra={}){stage=value;console.log(JSON.stringify({time:new Date().toISOString(),stage,...extra}))}
function secure(file,folder=false){
  const st=fs.lstatSync(file);
  assert(st.uid===process.getuid()&&!(st.mode&0o077)&&(folder?st.isDirectory():st.isFile()));
  return file;
}
const read=file=>fs.readFileSync(secure(dir+"/"+file),"utf8").trim();
async function main(){
  assert(!process.env.PWDEBUG&&!process.env.DEBUG);
  assert(process.env.HOME?.startsWith("/dev/shm/")&&process.env.TMPDIR?.startsWith("/dev/shm/"));
  assert(/^\/tmp\/ri-[\w.-]+\/fixture$/.test(dir));
  assert(resolve(dir,"../ui")===evidence);
  secure(dir,true);
  secure(evidence,true);
  const project=read("project-id"),template=read("template-id");
  assert(/^[\w-]+$/.test(project)&&/^vmimg_[\w-]+$/.test(template));
  const cert=new X509Certificate(read("server.crt")),ca=new X509Certificate(read("ca.crt"));
  assert(cert.checkIP("127.0.0.1")&&cert.verify(ca.publicKey));
  const man=fs.readFileSync(secure((listOnly?resolve(dir,"../web-hotfix"):dir)+"/cand.manifest"),"utf8");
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

  mark("private site pinned",{browser:browser.version()});
  const handoff=JSON.parse(fs.readFileSync(secure(resolve(dir,"../mcp/snapshots.json")),"utf8"));
  const expected=handoff.snapshots;
  assert(handoff.project_id===project&&expected.length===2);
  assert.deepEqual(expected.map(s=>s.state).sort(),["consumed","ready"]);
  for(const item of expected){
    assert(/^sandbox_[a-z0-9]+$/.test(item.sandbox_id)&&/^[\w-]+$/.test(item.snapshot_id));
    owned.add(item.sandbox_id);
  }
  assert.equal(owned.size,2);
  if(listOnly){
    await check("member",expected,project,template);
    mark("sandbox list passed",{rows:expected.length,readOnly:true});
    return;
  }
  const first=await check("member",expected,project,template);
  const other=await check("other",[],project,template);
  assert(first.user_id!==other.user_id&&first.tenant_id===other.tenant_id);
  assert(!violation);
  mark("passed",{snapshots:2,other:0,readOnly:true});
}
async function guard(route,owner,view){
  const req=route.request(), url=new URL(req.url()), p=url.pathname;
  assert(url.origin===origin&&req.method()==="GET"&&!req.redirectedFrom()&&!url.username&&!url.password);
  if(!p.startsWith("/api/")){
    assert(/^\/assets\/[\w.-]+\.(js|css)$/.test(p)||p===entry||p==="/login");
  }else{
    const headers=await req.allHeaders();
    assert(headers["x-runisle-console"]==="1"&&!headers.cookie&&!headers["x-csrf-token"]&&(p===api+"/auth/session"||headers.authorization));
    if(listOnly&&p===api+"/runtime-providers")assert(owner);
    else if(p===api+"/vm-images")assert(owner&&listOnly);
    else if(p===history)assert(!listOnly&&url.searchParams.get("limit")==="25"&&!url.searchParams.has("sandbox_id"));
    else if(p===boxes)assert(owner&&view.lifecycle);
    else if(p.startsWith(boxes+"/")){
      const [,id,sub]=p.match(/^\/api\/v1\/sandboxes\/([\w-]+)(?:\/(readiness|network|events|settings|snapshots))?$/)||[];
      assert(owner&&owned.has(id)&&(view.detail===id||view.policy===id&&sub==="readiness"));
    }else if(p.startsWith(api+"/workspaces/"))assert(owner&&view.workspaces.get(view.detail)?.has(p));
    else if(p===api+"/sandbox-artifacts")assert(owner&&view.detail&&url.searchParams.get("sandbox_id")===view.detail);
    else if(p===api+"/outbound-policies")assert(owner&&view.detail);
    else assert(/^\/api\/v1\/(auth\/session|me|projects|tenants\/[\w-]+)$/.test(p)||owner&&view.detail&&
      (p===api+"/me/guest-settings"||p===api+"/projects/"+view.project+"/access"||p===api+"/projects/"+view.project+"/outbound"));
  }
  return route.continue();
}
async function response(page,path){
  const r=await page.waitForResponse(r=>new URL(r.url()).pathname===path);
  assert(r.ok()&&!violation);return r.json();
}
async function check(role,expected,project,template){
  const owner=role==="member";
  const context=await browser.newContext({serviceWorkers:"block",locale:"zh-CN",acceptDownloads:false,viewport:{width:1440,height:935}});
  const view={project,workspaces:new Map(),lifecycle:listOnly};
  await context.route("**/*",r=>guard(r,owner,view).catch(e=>{violation=true;console.log("blocked",String(e.stack).match(/lifecycle-snapshots-https.cjs:\d+/)?.[0]);return r.abort();}));
  await context.routeWebSocket("**/*",ws=>{violation=true;return ws.close();});
  const page=await context.newPage();
  page.setDefaultTimeout(15000);
  page.on("pageerror",()=>{violation=true;});
  const main=page.locator("main"),d=page.getByRole("dialog");
  const res=await page.goto(origin+entry);
  assert(res.ok()&&hash(await res.body())===hash(fs.readFileSync(resolve(dist,"index.html"))));
  await btn(page,"使用 API Key 登录").click();
  await page.locator('input[name="key"]').fill(read(role+"-token"));
  const [actor,data]=await Promise.all([response(page,api+"/me"),response(page,listOnly?boxes:history),btn(page,"登录").click()]);
  assert(actor.role==="member"&&actor.user_id&&actor.tenant_id);
  assert(data.items.length===expected.length&&!data.next_cursor);
  if(listOnly){
    await checkList(page,main,data,expected,view,template);
  }else if(!owner)await expect(main).toContainText("当前页没有可见的虚拟机快照");
  else {
    await expect(main.getByRole("combobox")).toHaveCount(0);
    for(const record of expected){
      const value=data.items.find(s=>s.snapshot_id===record.snapshot_id);
      assert(value&&value.project_id===project&&Date.parse(value.created_at)>0);
      for(const key of ["sandbox_id","state","kind","size_bytes","artifact_manifest_id","sandbox_name"])assert.equal(value[key],record[key]);
      const row=main.getByRole("row").filter({hasText:record.snapshot_id});
      await expect(row).toContainText(value.sandbox_id);
      await expect(row).toContainText(value.state==="ready"?"未消费":"已消费");
      await expect(row.locator("time")).toHaveAttribute("datetime",value.created_at);
      await expect(row.getByRole("link",{name:"打开沙箱"})).toHaveAttribute("href","/sandboxes/"+value.sandbox_id);
    }
    mark("real snapshot metadata matched across MCP and UI",{count:expected.length});
    await capture(page,"snapshots",main);
    view.lifecycle=true;
    const [rows]=await Promise.all([response(page,boxes),page.locator('a[href="/lifecycle"]').first().click()]);
    await expect(main.locator("[data-slot=card]")).toHaveCount(0);
    for(const record of expected){
      const box=rows.items.find(s=>s.sandbox_id===record.sandbox_id);
      assert(box&&box.is_owner&&box.project_id===project&&box.template_revision_id===template&&box.name===record.sandbox_name);
      view.workspaces.set(box.sandbox_id,new Set(box.workspace_ids.map(w=>api+"/workspaces/"+w)));
      const row=main.getByRole("row").filter({hasText:box.sandbox_id});
      await expect(row.locator("td").nth(0)).toContainText(box.name);
      await expect(row.locator("td").nth(1).getByRole("link")).toHaveText(box.sandbox_id);
      await expect(row.locator("td").nth(2).locator("time")).toHaveAttribute("datetime",box.created_at);
    }
    await capture(page,"lifecycle",main);
    const id=expected[0].sandbox_id;
    const trigger=btn(main.getByRole("row").filter({hasText:id}),"查看策略");
    view.policy=id;
    const [policy]=await Promise.all([response(page,boxes+"/"+id+"/readiness"),trigger.click()]);
    assert(policy.desired_state);
    await expect(d).toContainText(id);
    await expect(d.getByRole("link",{name:"管理此沙箱"})).toHaveAttribute("href","/sandboxes/"+id);
    await expect(d).toContainText("硬期限");
    await capture(page,"policy",d);
    await page.keyboard.press("Escape");await expect(trigger).toBeFocused();
    await trigger.click();
    view.detail=id;
    const [item]=await Promise.all([response(page,boxes+"/"+id),d.getByRole("link",{name:"管理此沙箱"}).click()]);
    assert(item.sandbox_id===id&&item.project_id===project&&item.is_owner);
    await page.waitForURL(origin+"/sandboxes/"+id);
    await expect(d).toHaveCount(0);
    mark("policy dialog and owner detail verified");
    await page.goBack();
    await expect(trigger).toBeVisible();
    await page.goBack();
    const record=expected[1];
    const open=main.getByRole("row").filter({hasText:record.snapshot_id}).getByRole("link",{name:"打开沙箱"});
    await expect(open).toBeVisible();
    view.detail=record.sandbox_id;
    const [detail]=await Promise.all([response(page,boxes+"/"+view.detail),open.click()]);
    assert(detail.sandbox_id===view.detail&&detail.project_id===project&&detail.is_owner);
    await page.waitForURL(origin+"/sandboxes/"+view.detail);
    mark("snapshot source opens correct sandbox");
  }
  await btn(page.locator("header"),"账户菜单").click();
  await page.getByRole("menuitem",{name:"退出登录"}).click();
  await btn(page.getByRole("alertdialog"),"退出登录").click();
  await page.getByText("登录控制台",{exact:true}).waitFor();
  await context.close();
  assert(!violation);
  return actor;
}
async function checkList(page,main,data,expected,view,template){
  const rowFor=id=>main.getByRole("row").filter({hasText:id});
  for(const {sandbox_id:id,sandbox_name:name} of expected){
    const box=data.items.find(item=>item.sandbox_id===id);
    assert(box&&box.project_id===view.project&&box.is_owner&&box.template_revision_id===template&&box.name===name);
    view.workspaces.set(id,new Set(box.workspace_ids.map(w=>api+"/workspaces/"+w)));
    const row=rowFor(id),cells=row.locator("td");
    await expect(cells.nth(0)).toContainText(name.trim()||"未命名沙箱");
    await expect(cells.nth(0)).not.toContainText(id);
    await expect(cells.nth(0).getByRole("link")).toHaveText(name.trim()||"未命名沙箱");
    await expect(cells.nth(0).getByRole("link")).toHaveAttribute("href","/sandboxes/"+id);
    await expect(row.getByRole("link")).toHaveCount(2);
    await expect(cells.nth(1).getByRole("link")).toHaveText(id);
    await expect(cells.nth(1).getByRole("link")).toHaveAttribute("href","/sandboxes/"+id);
  }
  for(const label of ["沙箱名称","沙箱 ID","创建时间"])await expect(main.getByRole("columnheader",{name:label,exact:true})).toBeVisible();
  await expect(btn(main,"查看策略")).toHaveCount(0);
  await capture(page,"sandboxes",main);
  mark("owner list, names and separate ID links matched",{rows:data.items.length});
  const fresh=await response(page,boxes);
  assert(fresh.items.length===expected.length&&expected.every(x=>fresh.items.some(b=>b.sandbox_id===x.sandbox_id&&b.name===x.sandbox_name)));
  const id=expected[1].sandbox_id;
  view.detail=id;
  const [item]=await Promise.all([response(page,boxes+"/"+id),rowFor(id).locator("td").nth(1).getByRole("link").click()]);
  assert(item.sandbox_id===id&&item.project_id===view.project&&item.is_owner&&item.name===expected[1].sandbox_name);
  await page.waitForURL(origin+"/sandboxes/"+id);
  await expect(main.getByRole("heading",{name:"沙箱详情"})).toBeVisible();
  await page.goBack();
  await expect(rowFor(id)).toBeVisible();
  const [list]=await Promise.all([response(page,boxes),page.locator('a[href="/lifecycle"]').first().click()]);
  assert(list.items.some(b=>b.sandbox_id===id));
  await expect(rowFor(id).locator("td").nth(1).getByRole("link")).toHaveText(id);
  await expect(rowFor(id).locator("td").nth(2).locator("time")).toHaveAttribute("datetime",item.created_at);
  const trigger=btn(rowFor(id),"查看策略");
  view.policy=id;
  await trigger.click();
  await expect(page.getByRole("dialog")).toContainText("硬期限");
  await page.keyboard.press("Escape");
  await expect(trigger).toBeFocused();
  mark("refreshed, ID detail and lifecycle dialog verified");
}
async function capture(page,name,scope){
  for(const width of [390,1440]){
    await page.setViewportSize({width,height:width===390?1180:935});
    await page.evaluate(()=>document.fonts.ready.then(()=>true));
    assert(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth+1));
    assert(await scope.evaluate(el=>el.scrollWidth<=el.clientWidth+1));
    const table=scope.locator("[data-slot=table-container]");
    if(await table.count())await singleRows(scope);
    const mask=[scope.locator('code, [data-slot=dialog-description], a[href^="/operations/"]')];
    if(name==="sandboxes"&&width===390){
      for(const label of ["沙箱名称","沙箱 ID","创建时间"])await expect(scope.getByRole("columnheader",{name:label,exact:true})).toBeVisible();
    }
    if(name==="lifecycle"||name==="sandboxes")mask.push(scope.locator("td:first-child a, td:first-child span.font-medium, td:nth-child(2) a"));
    if(name==="snapshots")mask.push(scope.locator("td:nth-child(-n+3) span.font-medium"));
    if(name!=="policy")await page.evaluate(()=>window.scrollTo(0,0));
    await scope.screenshot({path:resolve(evidence,name+"-"+width+".png"),animations:"disabled",mask,maskColor:"#94a3b8"});
  }
}
main().catch(e=>{
  console.error(JSON.stringify({stage,kind:e.name,line:e.stack.match(/lifecycle-snapshots-https.cjs:\d+/g),violation}));
  process.exitCode=1;
}).finally(()=>browser?.close());
