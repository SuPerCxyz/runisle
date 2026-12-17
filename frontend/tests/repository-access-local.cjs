// Offline synthetic data only. No live repository, credentials, trace or network.
const { chromium, expect } = require("@playwright/test");
const assert = require("node:assert/strict");
const origin = "https://repo.invalid";
const dist = process.env.RUNISLE_UI_DIST || __dirname+"/../dist";
const api = "/api/v1", path = api+"/me/repository-access";
const btn=(p,name)=>p.getByRole("button",{name,exact:true});
const marker="syntheticTestInputOnly";
const destination={name:"Docs",project_id:"sample",host:"git.example.org",port:22,username:"git",
  repository_path:"team/docs.git",host_key_sha256:"SHA256:"+"A".repeat(43)};
let browser, item, error, stale, writes=0, role="member", available=true;
const keys=new Set();
async function respond(route){
  const req=route.request(),url=new URL(req.url()),p=url.pathname;
  assert(url.origin===origin&&!req.url().includes(marker));
  const ok=(json,status=200)=>route.fulfill({json,status});
  if(req.method()==="GET"){
    if(p==="/sandboxes")return route.fulfill({path:dist+"/index.html"});
    if(/^\/assets\/[\w-]+\.(js|css)$/.test(p))return route.fulfill({path:dist+p});
    if(p===api+"/auth/session")return ok({user_id:"local",tenant_id:"tenant",role,username:"local",
      csrf_token:"local",must_change_password:false,expires_at:new Date(Date.now()+3600000).toISOString()});
    if(p===api+"/tenants/tenant")return ok({name:"Local"});
    if(p===path&&role!=="viewer")return ok({available,items:item?[item]:[]});
    if(p===api+"/projects")return ok({items:[{name:"Docs",project_id:"sample",state:"active"}]});
    if(p===api+"/projects/sample/access")return ok({items:[],project_id:"sample",state:"active",can_write:true});
    throw Error("unexpected GET");
  }
  const h=req.headers(),key=h["idempotency-key"];
  assert(role==="member"&&key&&!keys.has(key)&&h["x-csrf-token"]==="local"&&h["x-runisle-console"]==="1");
  keys.add(key);writes++;
  if(req.method()==="POST"){
    assert(p===path&&available&&!item);
    assert.deepEqual(req.postDataJSON(),{...destination,auth_type:"ssh_password",secret:marker,enabled:true});
    const now=new Date().toISOString();
    item={...destination,access_id:"access_local",version:1,enabled:true,auth_type:"ssh_password",created_at:now,updated_at:now};
    return ok(item,201);
  }
  assert(p===path+"/"+item.access_id&&h["if-match"]===JSON.stringify(String(item.version)));
  if(req.method()==="DELETE"){
    assert(!req.postData());
    const previous=item;item=undefined;
    return ok(previous);
  }
  assert.equal(req.method(),"PATCH");
  const patch=req.postDataJSON();
  if(stale){stale=false;item.version++;return ok({code:"STALE_VERSION",message:marker},409);}
  if("enabled" in patch){
    assert.deepEqual(patch,{enabled:!item.enabled});item.enabled=patch.enabled;
  }else{
    assert.equal(patch.auth_type,"ssh_private_key");
    assert(patch.secret.includes(marker)&&!patch.enabled);
    item.auth_type=patch.auth_type;
  }
  item.version++;
  return ok(item);
}
async function run(width){
  available=true;item=undefined;role="member";
  const page=await browser.newPage({viewport:{width,height:844},serviceWorkers:"block"});
  page.setDefaultTimeout(5000);
  await page.route("**/*",r=>respond(r).catch(()=>{error=true;return r.abort();}));
  page.on("console",m=>{if(m.text().includes(marker))error=true;});
  const url=origin+"/sandboxes?view=repository-access";
  await page.goto(url);
  const d=page.getByRole("dialog");
  const select=async(id,name)=>{
    await d.locator("#"+id).click();
    await page.getByRole("option",{name}).click();
  };
  const submit=async(name)=>{
    await d.getByRole("checkbox",{name:/已核对项目|确认永久撤销/}).click();
    await btn(d,name).click();
  };
  const edit=async(name)=>btn(page.locator("main"),name).click();
  const saved=async()=>{
    await expect(d).toHaveCount(0);
    assert(!error);
    await expect(page.locator("body")).not.toContainText(marker);
    assert(!await page.evaluate(value=>JSON.stringify([localStorage,sessionStorage,location.href]).includes(value),marker));
    assert(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth));
  };
  await edit("新增仓库授权");
  await select("grant-project",/Docs/);
  for(const [field,key] of [["授权名称","name"],["SSH 主机","host"],["SSH 用户名","username"],
    ["仓库路径","repository_path"],["主机公钥指纹","host_key_sha256"]]){
    await d.getByLabel(field,{exact:true}).fill(destination[key]);
  }
  await select("grant-method","SSH 密码");
  await d.locator("#grant-input").fill(marker);
  await d.getByLabel("仓库路径",{exact:true}).fill("other/docs.git");
  await expect(d.locator("#grant-input")).toHaveValue("");
  await d.getByLabel("仓库路径",{exact:true}).fill(destination.repository_path);
  await d.locator("#grant-input").fill(marker);
  await submit("保存仓库授权");await saved();
  await edit("停用授权");await submit("停用授权");await saved();
  assert(!item.enabled);
  await edit("轮换凭据");await select("grant-method","SSH 私钥");
  await d.locator("#grant-input").setInputFiles({name:"dummy",mimeType:"text/plain",
    buffer:Buffer.from("-----BEGIN OPENSSH PRIVATE KEY-----\n"+marker+"\n-----END OPENSSH PRIVATE KEY-----\n")});
  await submit("轮换凭据");await saved();
  assert(!item.enabled&&item.auth_type==="ssh_private_key");
  stale=true;
  await edit("启用授权");await submit("启用授权");
  await expect(d.getByRole("alert")).toContainText("授权已变化");
  await expect(d).not.toContainText(marker);
  await btn(d,"刷新授权列表").click();
  await expect(page.locator("article")).toContainText("版本 "+item.version);
  await edit("启用授权");await submit("启用授权");await saved();
  available=false;await page.reload();
  await expect(btn(page,"新增仓库授权")).toBeDisabled();
  await expect(btn(page,"轮换凭据")).toBeDisabled();
  await edit("停用授权");await submit("停用授权");await saved();
  await edit("撤销授权");await submit("撤销授权");await saved();
  await expect(page.getByText("暂无个人仓库授权。")).toBeVisible();
  role="viewer";await page.reload();
  await expect(page.getByText("查看者不能管理仓库授权。")).toBeVisible();
  await page.close();
}
(async()=>{
  browser=await chromium.launch({headless:true});
  for(const width of [1440,390])await run(width);
  assert(!error&&writes===14);
  console.log(JSON.stringify({writes,widths:[1440,390],status:"passed"}));
})().catch(e=>{
  console.error(JSON.stringify({kind:e.name,line:e.stack.match(/repository-access-local.cjs:\d+/g),writes,error}));
  process.exitCode=1;
}).finally(()=>browser?.close());
