// Only a disposable loopback site. One new snapshot from the independent MCP handoff.
// Run "artifacts" and "reclaim" separately. "verify" is strictly read-only for snapshot data.
const {singleRows,scrollRow}=require("./single-row.cjs");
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
let browser, stage="setup", failureStage, cleanupState="none", violation=false;
const btn=(page,name)=>page.getByRole("button",{name,exact:true});
function mark(value,extra={}){stage=value;console.log(JSON.stringify({time:new Date().toISOString(),stage,...extra}))}
function secure(file,folder=false){
  const st=fs.lstatSync(file);
  assert(st.uid===process.getuid()&&!(st.mode&0o077)&&(folder?st.isDirectory():st.isFile()));
  return file;
}
const read=file=>fs.readFileSync(secure(dir+"/"+file),"utf8").trim();

const command=process.argv[2], history=api+"/sandbox-snapshots", artifacts=api+"/sandbox-artifacts";
const entry=command==="artifacts"?"/sandboxes":"/snapshots";
const response=(page,path)=>page.waitForResponse(r=>new URL(r.url()).pathname===path);
const sandbox=id=>boxes+"/"+id;
const intentFile="reclaim-intent.json", receiptFile="reclaim-receipt.json";
const recordFile=name=>resolve(evidence,name);
function hasRecord(name){try{fs.lstatSync(recordFile(name));return true}catch(e){if(e.code==="ENOENT")return false;throw e}}
function saveRecord(name,value){
  const file=recordFile(name), fd=fs.openSync(file,"wx",0o600);
  try{fs.writeSync(fd,JSON.stringify(value)+"\n");fs.fsyncSync(fd)}finally{fs.closeSync(fd)}
  secure(file);
  return value;
}
const loadRecord=name=>JSON.parse(fs.readFileSync(secure(recordFile(name)),"utf8"));
let target,artifact,projectID,templateID,owner,pair,approved=false,deletes=0,downloads=0,deleteIntent;
function verifyReclaimRecord(){
  const intent=loadRecord(intentFile),receipt=loadRecord(receiptFile),path=sandbox(target.sandbox_id)+"/snapshots/"+target.snapshot_id;
  assert.equal(intent.command,"reclaim");
  assert.equal(intent.channel,"web");
  assert.equal(intent.sandbox_id,target.sandbox_id);
  assert.equal(intent.snapshot_id,target.snapshot_id);
  assert.equal(intent.role,"member");
  assert.equal(intent.method,"DELETE");
  assert.equal(intent.path,path);
  assert.match(intent.idempotency_key_sha256,/^[0-9a-f]{64}$/);
  assert.equal(receipt.sandbox_id,target.sandbox_id);
  assert.equal(receipt.snapshot_id,target.snapshot_id);
  assert.equal(receipt.idempotency_key_sha256,intent.idempotency_key_sha256);
  assert.equal(receipt.request_count,1);
  assert.equal(receipt.status,200);
  assert.equal(receipt.state,"consumed");
  assert.equal(receipt.reclaim_state,"reclaimed");
  return {intent,receipt};
}
async function main(){
  assert(!process.env.PWDEBUG&&!process.env.DEBUG);
  assert(process.env.HOME?.startsWith("/dev/shm/")&&process.env.TMPDIR?.startsWith("/dev/shm/"));
  assert(/^\/tmp\/ri-mcp74\.[\w-]+\/fixture$/.test(dir));
  assert(resolve(dir,"../ui")===evidence);
  assert(["artifacts","reclaim","verify"].includes(command));
  secure(dir,true);
  secure(evidence,true);
  if(command==="reclaim")for(const name of [intentFile,receiptFile])
    assert(!hasRecord(name),"Web reclaim was already attempted. Verify the original operation before any retry.");
  if(command==="verify")for(const name of [intentFile,receiptFile])
    assert(hasRecord(name),"Web reclaim intent and receipt are required before verification.");
  const project=read("project-id"),template=read("template-id");
  assert(/^[\w-]+$/.test(project)&&/^vmimg_[\w-]+$/.test(template));
  const cert=new X509Certificate(read("server.crt")),ca=new X509Certificate(read("ca.crt"));
  assert(cert.checkIP("127.0.0.1")&&cert.verify(ca.publicKey));
  const man=fs.readFileSync(secure(resolve(dir,"cand.manifest")),"utf8");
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
  const handoff=JSON.parse(fs.readFileSync(secure(resolve(dir,"../mcp/expected.json")),"utf8"));
  projectID=project;
  templateID=template;
  assert.equal(project,handoff.project_id);
  pair=handoff.snapshots;
  assert.deepEqual(pair.map(s=>s.channel).sort(),["mcp","web"]);
  assert(new Set(pair.map(s=>s.snapshot_id)).size===2);
  for(const s of pair)assert(/^[\w-]+$/.test(s.snapshot_id)&&/^sandbox_[a-z0-9]+$/.test(s.sandbox_id)&&s.size_bytes>0);
  target=pair.find(s=>s.channel==="web");
  artifact=handoff.artifact;
  assert(/^[\w-]+$/.test(artifact.artifact_id)&&/^sandbox_[a-z0-9]+$/.test(artifact.sandbox_id));
  assert(/^[0-9a-f]{64}$/.test(artifact.sha256)&&artifact.size_bytes>0&&artifact.size_bytes<=8388608);
  if(command==="verify")verifyReclaimRecord();
  for(const role of command==="artifacts"?["member","password","other"]:["member","other"])await check(role);
  if(command==="reclaim")verifyReclaimRecord();
  assert(!violation&&deletes===Number(command==="reclaim")&&downloads===(command==="artifacts"?3:0));
  mark("passed",{command,deletes,downloads});
}
async function guard(route,role,view){
  const req=route.request(),u=new URL(req.url()),p=u.pathname,m=req.method();
  assert(u.origin===origin&&!req.redirectedFrom()&&!u.username&&!u.password);
  if(!p.startsWith("/api/")){
    assert(m==="GET"&&(/^\/assets\/[\w.-]+\.(js|css)$/.test(p)||p===entry||p==="/login"));
    return route.continue();
  }
  const h=await req.allHeaders();
  assert(h["x-runisle-console"]==="1");
  if(m==="POST"){
    assert(role==="password"&&/^\/api\/v1\/auth\/(login|logout)$/.test(p)&&!h.authorization);
    if(p.endsWith("logout"))assert(h["x-csrf-token"]);
    return route.continue();
  }
  if(p!==api+"/auth/session"){
    if(role==="password")assert(h["x-csrf-token"]&&!h.authorization);
    else assert(h.authorization&&!h.cookie&&!h["x-csrf-token"]);
  }
  if(m==="DELETE"){
    assert(command==="reclaim"&&role==="member"&&approved&&deletes===0&&!violation&&!deleteIntent);
    assert(p===sandbox(target.sandbox_id)+"/snapshots/"+target.snapshot_id&&!u.search&&!req.postData());
    const key=h["idempotency-key"];
    assert(/^[0-9a-f]{32}$/.test(key)&&!h["if-match"]);
    deleteIntent=saveRecord(intentFile,{command:"reclaim",channel:"web",sandbox_id:target.sandbox_id,
      snapshot_id:target.snapshot_id,role,method:"DELETE",path:p,idempotency_key_sha256:hash(key),
      approved_at:new Date().toISOString()});
    approved=false;deletes++;
    return route.continue();
  }
  assert(m==="GET");
  if(p.startsWith(artifacts+"/"))assert(role!=="other"&&p===artifacts+"/"+artifact.artifact_id+"/download"&&command==="artifacts");
  else if(p===artifacts)assert(!u.searchParams.has("sandbox_id")||u.searchParams.get("sandbox_id")===view.detail);
  else if(p.startsWith(boxes+"/"))assert(view.detail&&["","/events","/readiness","/network","/settings","/snapshots"].some(s=>p===sandbox(view.detail)+s));
  else if(view.detail&&p.startsWith(api+"/workspaces/"))assert(view.workspaces.has(p));
  else assert([api+"/me",api+"/auth/session",api+"/projects",api+"/runtime-providers",api+"/vm-images",api+"/outbound-policies",history,boxes].includes(p)||
    /^\/api\/v1\/tenants\/[\w-]+$/.test(p)||view.detail&&[api+"/me/guest-settings",api+"/projects/"+projectID,api+"/projects/"+projectID+"/outbound",
      api+"/projects/"+projectID+"/access"].includes(p));
  return route.continue();
}
async function signOut(page,role,{cleanup=false}={}){
  const timeout=cleanup?5000:15000;
  if(cleanup){
    if(page.isClosed()||new URL(page.url()).pathname==="/login")return;
    await page.keyboard.press("Escape").catch(()=>{});
  }else mark("logout",{role});
  await btn(page.locator("header"),"账户菜单").click({timeout});
  await page.getByRole("menuitem",{name:"退出登录",exact:true}).click({timeout});
  const confirm=btn(page.getByRole("alertdialog"),"退出登录");
  if(role==="password"){
    const [reply]=await Promise.all([
      page.waitForResponse(r=>new URL(r.url()).pathname===api+"/auth/logout",{timeout}),
      confirm.click({timeout}),
    ]);
    assert.equal(reply.status(),200);
    assert.deepEqual(await reply.json(),{logged_out:true});
  }else await confirm.click({timeout});
  await page.waitForURL(url=>url.origin===origin&&url.pathname==="/login",{timeout});
  await page.getByText("登录控制台",{exact:true}).waitFor({timeout});
  if(!cleanup)mark("signed-out",{role,serverReceipt:role==="password"});
}
async function check(role){
  const mobile=role==="password";
  let ctx,page,loggedIn=false;
  try{
    ctx=await browser.newContext({viewport:{width:mobile?390:1440,height:920},hasTouch:true,
      serviceWorkers:"block",acceptDownloads:command==="artifacts",locale:"zh-CN"});
    const view={workspaces:new Set()};
    await ctx.route("**/*",r=>guard(r,role,view).catch(e=>{
      violation=true;mark("blocked",{line:String(e.stack).match(/reclaim-https.cjs:\d+/)?.[0]});return r.abort();
    }));
    await ctx.routeWebSocket("**/*",ws=>{violation=true;return ws.close()});
    page=await ctx.newPage();
    const main=page.locator("main");
    page.setDefaultTimeout(15000);
    page.on("pageerror",()=>{violation=true;});
    mark("login",{role,command});
    const start=await page.goto(origin+entry);
    assert(start.ok()&&hash(await start.body())===hash(fs.readFileSync(resolve(dist,"index.html"))));
    if(mobile){
      await page.locator('input[name="username"]').fill(read("username"));
      await page.locator('input[name="current"]').fill(read("password"));
    }else{
      await btn(page,"使用 API Key 登录").click();
      await page.locator('input[name="key"]').fill(read(role+"-token"));
    }
    const [actor,data]=await Promise.all([response(page,mobile?api+"/auth/login":api+"/me"),
      response(page,command==="artifacts"?boxes:history),btn(page,"登录").click()]);
    assert(actor.ok()&&data.ok());
    loggedIn=true;
    const account=await actor.json(),items=(await data.json()).items;
    assert(account.role==="member"&&account.user_id&&account.tenant_id&&!account.must_change_password);
    if(role==="member")owner={user:account.user_id,tenant:account.tenant_id};
    assert(owner.tenant===account.tenant_id&&(owner.user===account.user_id)===(role!=="other"));
    if(command==="artifacts")await checkArtifacts(page,main,items,role,view);
    else await checkSnapshots(page,main,items,role,view);
    await signOut(page,role);
    loggedIn=false;
    await ctx.close();ctx=undefined;
    assert(!violation);
  }catch(error){
    failureStage=failureStage??stage;
    if(ctx&&loggedIn){
      cleanupState="attempted";
      try{await signOut(page,role,{cleanup:true});cleanupState="ok";mark("cleanup signed-out",{role})}
      catch{cleanupState="failed";violation=true}
    }
    throw error;
  }finally{
    if(ctx)await ctx.close().catch(()=>{});
  }
}
function confirmSource(box,id,view){
  assert(box&&box.sandbox_id===id&&box.project_id===projectID&&box.is_owner&&box.state==="DELETED");
  assert(box.template_revision_id===templateID);
  view.detail=id;
  view.workspaces=new Set(box.workspace_ids.map(w=>api+"/workspaces/"+w));
}
async function checkArtifacts(page,main,items,role,view){
  mark("exports",{role});
  if(role==="member"){
    const id=artifact.sandbox_id;
    confirmSource(items.find(s=>s.sandbox_id===id),id,view);
    const [detail]=await Promise.all([response(page,artifacts),main.locator('a[href="/sandboxes/'+id+'"]').first().click()]);
    assert(new URL(detail.url()).searchParams.get("sandbox_id")===id);
    await download(page,detail);
  }
  const [list]=await Promise.all([response(page,artifacts),main.getByRole("link",{name:"我的产物",exact:true}).click()]);
  assert(list.ok()&&!new URL(list.url()).searchParams.has("sandbox_id"));
  if(role==="other"){
    assert((await list.json()).items.every(i=>i.artifact_id!==artifact.artifact_id));
    await expect(main.getByRole("listitem").filter({hasText:artifact.sha256})).toHaveCount(0);
    mark("other account cannot see saved item");
  }else await download(page,list);
}
async function download(page,res){
  assert(res.ok());
  const item=(await res.json()).items.find(row=>row.artifact_id===artifact.artifact_id);
  assert(item&&item.project_id===projectID);
  for(const key of ["sandbox_id","artifact_id","sha256","size_bytes","filename"])assert(item[key]===artifact[key]);
  assert(Date.parse(item.expires_at)-Date.parse(item.created_at)===86400000);
  const card=page.getByRole("region",{name:"已导出产物",exact:true});
  const row=card.getByRole("listitem").filter({hasText:item.sha256}).filter({hasText:item.filename});
  await expect(row).toHaveCount(1);
  await singleRows(card);
  if(page.viewportSize().width===390)await scrollRow(page,card.locator(".record-list"),btn(row,"下载"));
  const [file,reply]=await Promise.all([page.waitForEvent("download"),response(page,artifacts+"/"+item.artifact_id+"/download"),btn(row,"下载").click()]);
  const h=reply.headers();
  assert(reply.status()===200&&h["content-type"]==="application/octet-stream"&&h["content-disposition"]==='attachment; filename="'+item.filename+'"');
  assert(h["content-digest"]==="sha-256=:"+Buffer.from(item.sha256,"hex").toString("base64")+":");
  assert(file.suggestedFilename()===item.filename);
  const digest=createHash("sha256");
  let bytes=0;
  for await(const part of await file.createReadStream()){bytes+=part.length;digest.update(part)}
  await file.delete();
  assert(bytes===item.size_bytes&&digest.digest("hex")===item.sha256);
  downloads++;
  mark("browser attachment matches MCP",{bytes,downloads});
}
async function checkSnapshots(page,main,rows,role,view){
  mark("snapshots",{role});
  if(role==="other"){
    assert(!rows.some(r=>pair.some(s=>s.snapshot_id===r.snapshot_id)));
    for(const s of pair)await expect(main).not.toContainText(s.snapshot_id);
    mark("other account cannot see snapshot history");
    return;
  }
  const row=main.getByRole("row").filter({hasText:target.snapshot_id});
  for(const s of pair){
    const current=rows.find(r=>r.snapshot_id===s.snapshot_id);
    assert(current&&current.project_id===projectID&&current.sandbox_id===s.sandbox_id);
    assert(current.state==="consumed"&&current.size_bytes===s.size_bytes);
    if(command==="reclaim")assert(current.reclaim_state==="retained"&&current.can_reclaim===true);
    else assert(current.reclaim_state==="reclaimed"&&current.can_reclaim===false);
    await expect(main.getByRole("row").filter({hasText:s.snapshot_id})).toContainText(s.sandbox_id);
  }
  await singleRows(main);
  {
    const id=target.sandbox_id;
    const [res]=await Promise.all([response(page,boxes),page.locator('a[href="/sandboxes"]').first().click()]);
    assert(res.ok());
    confirmSource((await res.json()).items.find(s=>s.sandbox_id===id),id,view);
    if(!await page.locator('a[href="/snapshots"]').first().isVisible())
      await page.getByRole("button",{name:"存储",exact:true}).click();
    await page.locator('a[href="/snapshots"]').first().click();
    await page.waitForURL(url=>url.origin===origin&&url.pathname==="/snapshots");
    const [back]=await Promise.all([response(page,history),btn(main,"刷新").click()]);
    const current=(await back.json()).items.find(s=>s.snapshot_id===target.snapshot_id);
    assert(current?.sandbox_id===id&&current.project_id===projectID);
    if(command==="reclaim")assert(current.reclaim_state==="retained"&&current.can_reclaim);
  }
  if(command==="reclaim"){
    const id=target.sandbox_id;
    await page.setViewportSize({width:390,height:850});
    const trigger=btn(row,"回收文件"), dialog=page.getByRole("alertdialog");
    await scrollRow(page,main.locator(".row-scroll"),trigger);
    await trigger.click();
    for(const text of [target.snapshot_id,id,projectID,"无法撤销"])await expect(dialog).toContainText(text);
    await dialog.screenshot({path:evidence+"/reclaim-confirm.png",mask:[dialog.locator("dd code, dd span")],animations:"disabled"});
    await btn(dialog,"取消").click();
    await expect(trigger).toBeFocused();
    assert(!violation&&deletes===0);
    await trigger.click();
    await expect(dialog).toContainText(target.snapshot_id);
    approved=true;
    const [reply]=await Promise.all([response(page,sandbox(id)+"/snapshots/"+target.snapshot_id),btn(dialog,"确认回收").click()]);
    const status=reply.status();
    let receipt=null;
    try{receipt=await reply.json()}catch{}
    assert(deleteIntent&&deletes===1);
    saveRecord(receiptFile,{command:"reclaim",channel:"web",sandbox_id:target.sandbox_id,
      snapshot_id:target.snapshot_id,idempotency_key_sha256:deleteIntent.idempotency_key_sha256,
      request_count:1,status,state:receipt?.state??"",reclaim_state:receipt?.reclaim_state??"",
      received_at:new Date().toISOString()});
    mark("reclaim receipt",{status,deletes});
    assert.equal(status,200);
    assert(receipt&&receipt.snapshot_id===target.snapshot_id&&receipt.reclaim_state==="reclaimed"&&receipt.state==="consumed");
    await expect(dialog).toHaveCount(0);
  }
  await expect(row).toContainText("文件已回收");
  await expect(row.getByRole("button")).toHaveCount(0);
  await singleRows(main);
  const [detail,list]=await Promise.all([response(page,sandbox(target.sandbox_id)),response(page,sandbox(target.sandbox_id)+"/snapshots"),
    row.getByRole("link",{name:"打开沙箱"}).click()]);
  confirmSource(await detail.json(),target.sandbox_id,view);
  const saved=(await list.json()).items.find(s=>s.snapshot_id===target.snapshot_id);
  assert(saved?.reclaim_state==="reclaimed"&&saved.state==="consumed"&&!saved.can_reclaim);
  const entry=main.getByRole("listitem").filter({hasText:target.snapshot_id});
  await expect(entry).toContainText("文件已回收");
  await expect(entry.getByRole("button")).toHaveCount(0);
  mark("reclaimed, consumed history retained in list and deleted sandbox");
}
main().catch(e=>{
  console.error(JSON.stringify({stage:failureStage??stage,kind:e.name,line:String(e.stack).match(/reclaim-https.cjs:\d+/g),
    violation,deletes,downloads,cleanupState}));
  process.exitCode=1;
}).finally(()=>browser?.close());
