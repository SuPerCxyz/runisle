// One phase at a time on a new, dedicated loopback test site with synthetic accounts.
// The MCP verifier checks actual repository effects between phases. Do not enable tracing.
const assert=require("node:assert/strict");
const fs=require("node:fs");
const {isDeepStrictEqual}=require("node:util");
const {randomBytes}=require("node:crypto");
const {expect}=require("@playwright/test");
const runSuite=require("./guest-settings-https.cjs");
const phases=["enroll","repair","suspend","rotate","resume","revoke","fresh","freshRevoke"];
const safeFields=new Set(["name","project_id","host","port","username","repository_path","host_key_sha256",
  "access_id","auth_type","enabled","version","created_at","updated_at"]);
const methods={password:"ssh_password",key:"ssh_private_key"};
const fixture=process.env.RUNISLE_UI_DISPOSABLE_FIXTURE;
async function run(ctx){
  const {phase,api,project,template,origin,login,logout,mark,save,load,btn,dialog,targets,
    expectWrite,receipt,secure,read}=ctx;
  const path=api+"/me/repository-access";
  const first=phase==="enroll", fresh=phase==="fresh", cleanup=phase==="freshRevoke";
  // A fresh fixture normally moves straight to suspend. Use repair only for the approved test rotation.
  const repaired=fs.existsSync(process.env.RUNISLE_UI_SHOTS+"/repair.ok");
  if(!first) assert(load((phase==="suspend"&&!repaired?"enroll":phases[phases.indexOf(phase)-1])+".ok").at);
  function verify(item){
    assert(item&&Object.keys(item).every(k=>safeFields.has(k)));
    assert(item.project_id===project&&item.version>0&&/^[\w-]+$/.test(item.access_id));
    const label=Object.keys(methods).find(k=>methods[k]===item.auth_type);
    assert(label&&Object.entries(targets[label]).every(([key,value])=>item[key]===value));
  }
  async function visit(role){
    const session=await login(role),{page}=session;
    if(role==="member"&&!first)await page.setViewportSize({width:390,height:844});
    await btn(page.locator("header"),"账户菜单").click();
    const data=await receipt(page,"GET",path,()=>page.getByRole("menuitem",{name:"我的仓库授权"}).click());
    await page.waitForURL(origin+"/sandboxes?view=repository-access");
    assert(data.available&&Array.isArray(data.items));
    data.items.forEach(verify);
    await expect(page.locator("main article")).toHaveCount(data.items.length);
    return {...session,role,items:data.items};
  }
  async function isolate(role){
    const {page,items}=await visit(role);
    assert.equal(items.length,0);
    await expect(page.getByText("暂无个人仓库授权。")).toBeVisible();
    await logout(page);
  }
  if(first)await isolate("member");
  const who=await visit(first||fresh?"password":"member"),{page,role,items}=who,d=dialog(page);
  const reference=first?{project_id:project,template_revision_id:template}:load("enroll.json");
  assert(reference.project_id===project&&reference.template_revision_id===template);
  assert.equal(items.length,first||fresh?0:cleanup?1:2);
  const card=name=>page.locator("main article").filter({has:page.getByRole("heading",{name,exact:true})});
  async function choose(id,name){
    await d.locator("#"+id).click();
    await page.getByRole("option",{name,exact:true}).click();
  }
  async function submit(kind,label,method,old,validate){
    const endpoint=old?path+"/"+old.access_id:path;
    await d.getByRole("checkbox",{name:/已核对项目|确认永久撤销/}).click();
    expectWrite(role,method,endpoint,validate);
    // The UI deliberately discards the response body. Confirm the status and refreshed list.
    const fresh=page.waitForResponse(r=>r.url()===origin+path&&r.request().method()==="GET");
    const [res]=await Promise.all([
      page.waitForResponse(r=>r.url()===origin+endpoint&&r.request().method()===method),
      btn(d,label).click(),
    ]);
    mark("grant response",{kind,method,status:res.status()});
    assert.equal(res.status(),method==="POST"?201:200);
    const reload=await fresh;
    assert(reload.ok());
    const data=await reload.json();
    data.items.forEach(verify);
    await expect(d).toHaveCount(0);
    assert(await page.evaluate(()=>document.documentElement.scrollWidth<=window.innerWidth));
    if(method==="DELETE"){
      assert(!data.items.some(i=>i.access_id===old.access_id));
      await expect(card(old.name)).toHaveCount(0);
      return;
    }
    const saved=data.items.find(i=>old?i.access_id===old.access_id:i.auth_type===methods[kind]);
    assert(saved&&saved.version===(old?old.version+1:1));
    assert(saved.auth_type===methods[kind]);
    await expect(card(saved.name)).toContainText("版本 "+saved.version);
    mark("repository grant metadata confirmed",{kind,method,version:saved.version,enabled:saved.enabled});
    return saved;
  }
  async function createOrRotate(kind,old){
    const target=targets[kind],auth_type=methods[kind];
    const name=old?.name??"Demo-"+kind+"-"+randomBytes(4).toString("hex");
    if(old)await btn(card(name),"轮换凭据").click();
    else {
      await btn(page.locator("main"),"新增仓库授权").click();
      await choose("grant-project",who.projectName+" · "+project);
      for(const [key,label] of [["name","授权名称"],["host","SSH 主机"],["port","SSH 端口"],["username","SSH 用户名"],
        ["repository_path","仓库路径"],["host_key_sha256","主机公钥指纹"]]){
        await d.getByLabel(label,{exact:true}).fill(String(key==="name"?name:target[key]));
      }
    }
    const input=d.locator("#grant-input");
    let demo;
    if(kind==="password"){
      if(!old)await choose("grant-method","SSH 密码");
      demo=fs.readFileSync(secure(fixture+"/demo-password"),"utf8").replace(/\n$/,"");
      assert(demo.length>0&&!/[\r\n]/.test(demo)&&demo===read("demo-password"));
      await input.fill(demo);
      assert((await input.inputValue())===demo);
      mark("synthetic single-line input confirmed",{matches:true});
    }else{
      await expect(input).toBeEnabled();
      await input.setInputFiles(secure(fixture+(old?"/demo-next":"/demo-key")));
    }
    const expected=old?{auth_type}:{...target,project_id:project,name,enabled:true,auth_type};
    const got=await submit(kind,old?"轮换凭据":"保存仓库授权",old?"PATCH":"POST",old,
      ({secret,...meta},headers)=>isDeepStrictEqual(meta,expected)&&typeof secret==="string"&&secret.length>0&&(kind!=="password"||secret===demo)&&
        (!old||headers["if-match"]===JSON.stringify(String(old.version))));
    if(kind==="password"){
      demo=undefined;
      mark("synthetic submission confirmed",{matches:true});
    }
    assert(got.enabled&&got.name===name);
    return got;
  }
  // Optional first-use recheck on an empty account after revoking the two original test grants.
  if(fresh){
    const single=await createOrRotate("password");
    assert(single.access_id!==reference.password_id&&single.access_id!==reference.key_id);
    save("fresh.json",{project_id:project,template_revision_id:template,password_id:single.access_id});
    await logout(page);
    return;
  }
  if(cleanup){
    const ref=load("fresh.json"),single=items[0];
    assert(ref.project_id===project&&ref.template_revision_id===template&&
      single.access_id===ref.password_id&&single.version===1&&single.enabled&&single.auth_type===methods.password);
    await btn(card(single.name),"撤销授权").click();
    await submit("password","撤销授权","DELETE",single,undefined);
    await expect(page.getByText("暂无个人仓库授权。")).toBeVisible();
    await logout(page);
    return;
  }
  if(first){
    for(const kind of Object.keys(methods)){
      const saved=await createOrRotate(kind);
      reference[kind+"_id"]=saved.access_id;
      save(kind+"-grant.json",{access_id:saved.access_id,version:saved.version});
    }
    assert(reference.password_id!==reference.key_id);
    save("enroll.json",reference);
    await logout(page);
    await isolate("other");
    const same=await visit("member");
    assert(same.items.length===2&&same.items.every(i=>[reference.password_id,reference.key_id].includes(i.access_id)));
    await logout(same.page);
    mark("same account sees both grants; other editor sees none");
    return;
  }
  for(const kind of Object.keys(methods)){
    const old=items.find(i=>i.access_id===reference[kind+"_id"]);
    assert(old&&old.auth_type===methods[kind]);
    const prior=load(kind+"-grant.json");
    const offset=kind==="password"?Number(repaired)+{repair:0,suspend:0,rotate:1,resume:1,revoke:2}[phase]:["resume","revoke"].includes(phase)?1:0;
    assert(old.version===prior.version+offset&&old.access_id===prior.access_id);
    if(phase==="repair"){
      assert(!repaired&&old.enabled&&old.version===1);
      if(kind==="password")await createOrRotate(kind,old);
    }else if(phase==="revoke"){
      await btn(card(old.name),"撤销授权").click();
      await submit(kind,"撤销授权","DELETE",old,undefined);
    }else if(phase==="rotate"){
      if(kind==="key")await createOrRotate(kind,old);
    }else if(kind==="password"){
      const enabled=phase==="resume";
      assert(old.enabled!==enabled);
      const label=enabled?"启用授权":"停用授权";
      await btn(card(old.name),label).click();
      const saved=await submit(kind,label,"PATCH",old,{enabled});
      assert(saved.enabled===enabled);
    }
  }
  if(phase==="revoke")await expect(page.getByText("暂无个人仓库授权。")).toBeVisible();
  await logout(page);
}
runSuite({kind:"repository",phases,run});
