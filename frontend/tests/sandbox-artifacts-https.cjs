// Dedicated loopback 0068 fixture only. No real user assets or credentials.
// expected.json is handed off by the independent MCP producer after export.
const assert = require("node:assert/strict");
const { createHash, X509Certificate } = require("node:crypto");
const { lstatSync, readFileSync } = require("node:fs");
const { resolve } = require("node:path");
const { chromium, expect } = require("@playwright/test");
const origin = "https://127.0.0.1:18971";
const dir = process.env.RUNISLE_UI_DISPOSABLE_FIXTURE;
const shots = process.env.RUNISLE_UI_SHOTS;
const api = "/api/v1/sandbox-artifacts";
const mode = process.argv[2];
let browser, expected, stage = "setup", violation = false, confirmed = 0;
const mark = value => { stage = value; console.log("check",value); };
const btn = (p,name) => p.getByRole("button",{name,exact:true});
const field = (p,name) => p.locator('input[name="'+name+'"]');
const sha = data => createHash("sha256").update(data).digest("hex");
const response = (page,path) => page.waitForResponse(r=>new URL(r.url()).pathname===path);
function verifyPath(path,directory=false) {
  const s=lstatSync(path);
  assert(s.uid===process.getuid() && !(s.mode & 0o077) && (directory?s.isDirectory():s.isFile()));
  return path;
}
const read = file => readFileSync(verifyPath(dir+"/"+file),"utf8").trim();
async function guard(r,role) {
  const req=r.request(),u=new URL(req.url()),p=u.pathname,m=req.method();
  assert(u.origin===origin&&!req.redirectedFrom()&&!u.username&&!u.password);
  if(!p.startsWith("/api/")){
    assert(m==="GET"&&(/^\/assets\/[\w.-]+\.(js|css)$/.test(p)||p==="/sandboxes"||p==="/login"));
    return r.continue();
  }
  const h=await req.allHeaders();
  assert(h["x-runisle-console"]==="1");
  if(m==="POST"){
    assert(role==="password"&&/^\/api\/v1\/auth\/(login|logout)$/.test(p)&&!h.authorization);
    if(p!=="/api/v1/auth/login")assert(h["x-csrf-token"]);
    return r.continue();
  }
  assert(m==="GET");
  if(p!=="/api/v1/auth/session"){
    if(role==="password")assert(h["x-csrf-token"]&&!h.authorization);
    else assert(h.authorization&&!h.cookie&&!h["x-csrf-token"]);
  }
  if(p.startsWith(api+"/"))assert(role!=="other"&&p===api+"/"+expected.artifact_id+"/download");
  else if(p!==api&&!/^\/api\/v1\/(auth\/session|me|tenants\/[\w-]+|projects|sandboxes|runtime-providers|vm-images)$/.test(p)) {
    assert(role==="member"&&mode==="live");
    assert(["","/readiness","/events","/snapshots"].some(s=>p==="/api/v1/sandboxes/"+expected.sandbox_id+s)||
      /^\/api\/v1\/workspaces\/[\w-]+$/.test(p));
  }
  return r.continue();
}
async function authenticate(page,role,owner){
  const res=await page.goto(origin+"/sandboxes");
  assert(res.ok()&&sha(await res.body())===sha(readFileSync(resolve(__dirname,"../dist/index.html"))));
  if(role==="password"){
    await field(page,"username").fill(read("username"));
    await field(page,"current").fill(read("password"));
    const [result]=await Promise.all([response(page,"/api/v1/auth/login"),btn(page,"登录").click()]);
    assert(result.ok());
    const account=await result.json();
    assert(account.role==="member"&&!account.must_change_password&&account.user_id===owner.user&&account.tenant_id===owner.tenant);
    return account;
  }
  await btn(page,"使用 API Key 登录").click();
  await field(page,"key").fill(read(role+"-token"));
  const [me]=await Promise.all([response(page,"/api/v1/me"),btn(page,"登录").click()]);
  assert(me.ok());
  const actor=await me.json();
  assert(actor.role==="member");
  return actor;
}
async function capture(card,name){
  if(!shots)return;
  await expect(card.locator("input, textarea")).toHaveCount(0);
  await card.screenshot({path:shots+"/artifacts-"+name+".png",mask:[card.locator("code")],maskColor:"#94a3b8",animations:"disabled"});
}
async function download(page,res,shot) {
  assert(res.ok());
  const payload=await res.json();
  const item=payload.items.find(row=>row.artifact_id===expected.artifact_id);
  assert(item&&item.project_id===read("project-id"));
  for(const key of ["sandbox_id","artifact_id","sha256","size_bytes","filename"])assert(item[key]===expected[key]);
  assert(Date.parse(item.expires_at)-Date.parse(item.created_at)===86400000);
  const card=page.getByRole("region",{name:"已导出产物",exact:true});
  const row=card.getByRole("listitem").filter({hasText:item.sha256});
  await expect(row).toContainText(item.filename);
  assert(await card.evaluate(element=>element.scrollWidth<=element.clientWidth+1));
  if(shot&&payload.items.length===1)await capture(card,shot);
  const [download,reply]=await Promise.all([page.waitForEvent("download"),response(page,api+"/"+item.artifact_id+"/download"),btn(row,"下载").click()]);
  const h=reply.headers();
  assert(reply.status()===200&&h["content-type"]==="application/octet-stream"&&h["content-disposition"]==='attachment; filename="'+item.filename+'"');
  assert(h["content-digest"]==="sha-256=:"+Buffer.from(item.sha256,"hex").toString("base64")+":");
  assert(download.suggestedFilename()===item.filename);
  const hash=createHash("sha256");
  let bytes=0;
  for await(const part of await download.createReadStream()){bytes+=part.length;hash.update(part)}
  await download.delete();
  assert(bytes===item.size_bytes&&hash.digest("hex")===item.sha256);
  confirmed++;
  console.log("attachment verified",bytes,"bytes, digest matches MCP");
}

async function main(){
  assert(!process.env.PWDEBUG&&!process.env.DEBUG);
  assert(process.env.HOME?.startsWith("/dev/shm/")&&process.env.TMPDIR?.startsWith("/dev/shm/"));
  assert(["live","destroyed"].includes(mode)&&/^\/tmp\/ri-artifacts\.[A-Za-z0-9_-]+\/ui-fixture$/.test(dir));
  verifyPath(dir,true);
  if(shots)verifyPath(shots,true);
  expected=JSON.parse(read("expected.json"));
  assert(/^[a-zA-Z0-9_-]+$/.test(expected.artifact_id)&&/^[a-zA-Z0-9_-]+$/.test(expected.sandbox_id));
  assert(/^[0-9a-f]{64}$/.test(expected.sha256)&&expected.size_bytes<=8388608);
  const cert=new X509Certificate(read("server.crt"));
  const ca=new X509Certificate(read("ca.crt"));
  assert(cert.checkIP("127.0.0.1")&&cert.verify(ca.publicKey));
  const pin=createHash("sha256").update(cert.publicKey.export({type:"spki",format:"der"})).digest("base64");
  browser=await chromium.launch({args:["--disable-background-networking","--disable-sync","--disable-quic",
    "--no-proxy-server","--disable-breakpad","--ignore-certificate-errors-spki-list="+pin,
    "--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1"]});
  assert(browser.version()===(process.env.RUNISLE_UI_TEST_BROWSER_VERSION??"151.0.7922.34"));
  console.log("Chromium",browser.version());
  let owner;
  for(const role of mode==="live"?["member"]:["member","other","password"]){
    mark(role+" login");
    const mobile=role==="password";
    const context=await browser.newContext({locale:"zh-CN",acceptDownloads:true,serviceWorkers:"block",
      viewport:mobile?{width:390,height:844}:{width:1440,height:920}});
    const page=await context.newPage();
    page.setDefaultTimeout(15000);
    await context.route("**/*",r=>guard(r,role).catch(()=>{violation=true;return r.abort()}));
    await context.routeWebSocket("**/*",ws=>{violation=true;return ws.close()});
    page.on("pageerror",()=>{violation=true});
    const actor=await authenticate(page,role,owner);
    assert(actor.user_id&&actor.tenant_id);
    if(!owner) owner={user:actor.user_id,tenant:actor.tenant_id};
    assert(owner.tenant===actor.tenant_id&&(owner.user===actor.user_id)===(role!=="other"));
    mark(role+" "+mode);
    const main=page.locator("main");
    if(mode==="live"){
      const [detail]=await Promise.all([response(page,api),main.locator('a[href="/sandboxes/'+expected.sandbox_id+'"]').first().click()]);
      assert(new URL(detail.url()).searchParams.get("sandbox_id")===expected.sandbox_id);
      await download(page,detail,"detail");
    }else{
      const [list]=await Promise.all([response(page,api),main.getByRole("link",{name:"我的产物",exact:true}).click()]);
      assert(list.ok()&&!new URL(list.url()).searchParams.has("sandbox_id"));
      if(role==="other"){
        assert((await list.json()).items.length===0);
        await expect(main).toContainText("暂无可下载的产物");
        await expect(btn(main,"下载")).toHaveCount(0);
      }else await download(page,list,mobile?"mobile":"desktop");
    }
    mark(role+" logout");
    await btn(page.locator("header"),"账户菜单").click();
    await page.getByRole("menuitem",{name:"退出登录"}).click();
    await btn(page.getByRole("alertdialog"),"退出登录").click();
    await page.getByText("登录控制台",{exact:true}).waitFor();
    await context.close();
    assert(!violation);
  }
  assert(confirmed===(mode==="live"?1:2));
  console.log("PASS",mode,confirmed,"browser downloads");
}
main().catch(e=>{
  console.error(JSON.stringify({stage,kind:e.name,line:String(e.stack).match(/sandbox-artifacts-https.cjs:\d+/)?.[0],violation,confirmed}));
  process.exitCode=1;
}).finally(()=>browser?.close());

