// GET-only browser acceptance on the disposable candidate. No customer data.
const {singleRows,scrollRow}=require("./single-row.cjs");
const {cases,layout}=require("./flat-lists.cjs");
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
  const man=fs.readFileSync(secure(resolve(dir,"../web-hotfix")+"/cand.manifest"),"utf8");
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
  const historical=JSON.parse(read("snapshots.json"));
  const live=JSON.parse(read("live.json"));
  assert(historical.project_id===project&&historical.snapshots.length===2);
  assert(/^sandbox_[a-z0-9]+$/.test(live.sandbox_id)&&live.name);
  const expected=[live,...historical.snapshots.map(s=>({sandbox_id:s.sandbox_id,name:s.sandbox_name}))];
  assert(new Set(expected.map(b=>b.sandbox_id)).size===3);
  const accounts=new Map();
  const entries=[...cases(project),["/lifecycle",null,null,"/sandboxes"],
    ["/snapshots",null,null,"/sandbox-snapshots"],["/overview",null,null,"/events"]];
  for(const [index,entry] of entries.entries()){
    if(process.argv.includes("--from-environments")&&index<9)continue;
    const role=["/hosts","/users","/api-keys","/audit"].includes(entry[0])?"admin":"member";
    await check(index,entry,role);
    if(entry[0]==="/network-policies")await check(index,entry,"admin");
  }
  assert(accounts.size===2&&!violation);
  mark("passed",{pages:entries.length-(process.argv.includes("--from-environments")?9:0),widths:[390,1440],readOnly:true});
  async function check(index,entry,role){
    const admin=role==="admin", [path,,,endpoint]=entry;
    const context=await browser.newContext({serviceWorkers:"block",locale:"zh-CN",hasTouch:true,acceptDownloads:false,viewport:{width:1440,height:1000}});
    const view={project,path,endpoint,workspaces:new Set()};
    mark("open",{index,role});
    await context.route("**/*",r=>guard(r,view).catch(e=>{
      violation=true;
      console.log("blocked",String(e.stack).match(/flat-lists-https.cjs:\d+/)?.[0]);
      return r.abort();
    }));
    await context.routeWebSocket("**/*",ws=>{violation=true;return ws.close();});
    const page=await context.newPage();
    page.setDefaultTimeout(12000);
    page.on("pageerror",()=>{violation=true;});
    const main=page.locator("main");
    const res=await page.goto(origin+path);
    assert(res.ok()&&hash(await res.body())===hash(fs.readFileSync(resolve(dist,"index.html"))));
    await btn(page,"使用 API Key 登录").click();
    await page.locator('input[name="key"]').fill(read(role+"-token"));
    const [actor,data]=await Promise.all([response(page,api+"/me"),response(page,api+endpoint),btn(page,"登录").click()]);
    assert(actor.role===role&&actor.user_id&&actor.tenant_id);
    for(const [type,other] of accounts)assert(actor.tenant_id===other.tenant_id&&((role===type)===(actor.user_id===other.user_id)));
    accounts.set(role,{tenant_id:actor.tenant_id,user_id:actor.user_id});
    assert(Array.isArray(data.items));
    const id=live.sandbox_id;
    for(const width of [1440,390]){
      await page.setViewportSize({width,height:1000});
      if(!entry[1]){
        await expect(main.getByRole("heading",{level:1})).toBeVisible();
        if(path==="/overview"){
          await expect(main.getByRole("group",{name:"资源用量"})).toBeVisible();
          await expect(main.getByRole("table",{name:"项目预览"})).toBeVisible();
        }
        if(path==="/snapshots"){
          for(const record of historical.snapshots){
            assert(data.items.some(b=>b.snapshot_id===record.snapshot_id&&b.sandbox_id===record.sandbox_id));
            await expect(main.getByRole("row").filter({hasText:record.snapshot_id})).toContainText(record.sandbox_id);
          }
        }
        if(path==="/lifecycle"){
          const row=main.getByRole("row").filter({hasText:id});
          const target=data.items.find(b=>b.sandbox_id===id);
          assert(target.is_owner&&target.project_id===project&&target.name===live.name);
          await expect(row.locator("td").nth(2).locator("time")).toHaveAttribute("datetime",target.created_at);
          const policy=btn(row,"查看策略");
          if(width===390)await scrollRow(page,main.locator(".row-scroll"),policy);
          view.detail=id;
          await Promise.all([response(page,boxes+"/"+id+"/readiness"),policy.click()]);
          await expect(page.getByRole("dialog")).toContainText(id);
          await page.keyboard.press("Escape");
          await expect(policy).toBeFocused();
        }
        await singleRows(main);
        assert(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth+1));
        continue;
      }
      const section=await layout(page,entry,false,admin);
      if(!admin&&(path==="/sandboxes"||path==="/network-policies")){
        for(const item of path==="/sandboxes"?expected:[live]){
          const box=data.items.find(b=>b.sandbox_id===item.sandbox_id);
          assert(box&&box.project_id===project&&box.is_owner&&box.name===item.name);
          assert(box.state===(item===live?"RUNNING":"DELETED"));
          if(item===live){
            assert(box.template_revision_id===template);
            view.workspaces=new Set(box.workspace_ids.map(w=>api+"/workspaces/"+w));
          }
          if(path==="/sandboxes"){
            const cells=section.getByRole("row").filter({hasText:item.sandbox_id}).locator("td");
            await expect(cells.nth(0)).toContainText(box.name.trim()||"未命名沙箱");
            await expect(cells.nth(1).getByRole("link")).toHaveText(item.sandbox_id);
            await expect(cells.nth(1).getByRole("link")).toHaveAttribute("href","/sandboxes/"+item.sandbox_id);
          }else{
            const link=section.getByRole("listitem").filter({hasText:id}).getByRole("link");
            await expect(link).toHaveAttribute("href","/network-policies?sandbox_id="+id);
          }
        }
        const mask=[main.locator("code,td:first-child span.font-medium,td:nth-child(2) a")];
        await page.evaluate(()=>window.scrollTo(0,0));
        const rect=await main.boundingBox();
        const clip={...rect,height:Math.min(rect.height,980-rect.y)};
        await page.screenshot({clip,path:resolve(evidence,"lists-"+index+"-"+width+".png"),animations:"disabled",mask,maskColor:"#94a3b8"});
      }
    }
    await page.setViewportSize({width:1440,height:1000});
    if(path==="/sandboxes"){
      view.detail=id;
      const [item]=await Promise.all([response(page,boxes+"/"+id),main.getByRole("link",{name:id,exact:true}).click()]);
      assert(item.sandbox_id===id&&item.project_id===project&&item.name===live.name&&item.state==="RUNNING"&&item.is_owner);
      await expect(main.getByRole("heading",{name:"沙箱详情"})).toBeVisible();
      await expect(main.locator("[data-slot=card]").first()).toBeVisible();
      await page.goBack();
      await expect(main.getByRole("link",{name:id,exact:true})).toBeVisible();
      mark("live sandbox, historical IDs, detail and back matched");
    }
    await btn(page.locator("header"),"账户菜单").click();
    await page.getByRole("menuitem",{name:"退出登录"}).click();
    await btn(page.getByRole("alertdialog"),"退出登录").click();
    await page.getByText("登录控制台",{exact:true}).waitFor();
    await context.close();
    assert(!violation);
    mark("layout and exit passed",{index,role});
  }
}
async function guard(route,view){
  const req=route.request(),url=new URL(req.url()),p=url.pathname;
  assert(url.origin===origin&&req.method()==="GET"&&!req.redirectedFrom()&&!url.username&&!url.password);
  if(!p.startsWith("/api/")){
    assert(/^\/assets\/[\w.-]+\.(js|css)$/.test(p)||p===view.path.split("?")[0]||p==="/login");
  }else{
    const headers=await req.allHeaders(),k=p.slice(api.length);
    assert(headers["x-runisle-console"]==="1"&&!headers.cookie&&!headers["x-csrf-token"]&&(p===api+"/auth/session"||headers.authorization));
    const project="/projects/"+view.project;
    if(p.startsWith(boxes+"/")){
      const [,id]=p.match(/^\/api\/v1\/sandboxes\/([\w-]+)(?:\/(?:readiness|network|events|settings|snapshots))?$/)||[];
      assert(id&&view.detail===id);
    }else if(p.startsWith(api+"/workspaces/"))assert(view.detail&&view.workspaces.has(p));
    else if(view.detail&&k==="/sandbox-artifacts")assert(url.searchParams.get("sandbox_id")===view.detail);
    else assert(/^\/api\/v1\/(auth\/session|me|projects|tenants\/[\w-]+)$/.test(p)||
      p===api+view.endpoint||[project,project+"/access",project+"/outbound"].includes(k)||
      view.path==="/sandboxes"&&(k==="/runtime-providers"||k==="/vm-images"||view.detail&&k==="/me/guest-settings")||
      view.path==="/network-policies"&&k==="/outbound-policies"||
      view.path==="/overview"&&k==="/sandboxes"||
      view.path==="/image-catalog"&&k==="/image-catalog"||
      view.path==="/environment-profiles"&&["/runtime-providers","/image-catalog"].includes(k)||
      view.path===project+"/environments"&&k==="/environment-profiles");
  }
  return route.continue();
}
async function response(page,path){
  const r=await page.waitForResponse(r=>new URL(r.url()).pathname===path);
  assert(r.ok()&&!violation);return r.json();
}
main().catch(e=>{
  console.error(JSON.stringify({stage,kind:e.name,line:e.stack.match(/flat-lists-https.cjs:\d+/g),violation}));
  process.exitCode=1;
}).finally(()=>browser?.close());
