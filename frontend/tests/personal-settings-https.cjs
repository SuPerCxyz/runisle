// Private disposable fixture only. Each command covers one phase and leaves a non-replayable receipt.
// Synchronize with the MCP operator after adminStart, plan and before mcpRead.
const assert=require("node:assert/strict");
const {expect}=require("@playwright/test");
const fs=require("node:fs");
const runSuite=require("./guest-settings-https.cjs");
const phases=["profile","create","adminStart","retire","plan","restore","retirePlan","legacy","legacyOff","mcpRead","clear"];
const initial={LANG:"C",GOPROXY:"off",PYTHONPATH:"/workspace/lib"};
const final={...initial,LANG:"C.UTF-8"};
const setting=(path,content)=>({path,content,enabled:true});
const variables=map=>Object.entries(map).map(([name,value])=>({name,value,enabled:true}));
const base={inherit_personal:true,home_files:[],variables:[],exclude_files:[],exclude_variables:[]};
const revision=data=>data.applied_personal_version===data.personal_version&&data.personal_version>0;
function metadata(data){
  for(const item of [...(data.home_files||[]),...(data.variables||[])]){
    assert(/^[a-f0-9]{64}$/.test(item.sha256)&&item.size_bytes>0);
    assert(!("value" in item)&&!("content" in item));
  }
}
async function run(ctx){
  const {phase,api,boxes,project,template,pip,git,owned,previous,origin,secure,login,logout,mark,
    save,load,hash,read,btn,dialog,area,expectWrite,receipt,state,openOwned,capture,create,power}=ctx;
  const personal=api+"/me/guest-settings";
  const files=[setting(".pip/pip.conf",pip),setting(".gitconfig",git)];
  const expected={files:Object.fromEntries(files.map(f=>[f.path,hash(f.content)])),variables:final};
  const old=read("old-sandbox-id");
  assert(/^sandbox_[\w-]+$/.test(old)&&!owned.has(old));
  const summary=row=>({created_at:row.created_at,name:row.name});
  const rowFor=(session,id)=>{
    const row=session.list.items.find(s=>s.sandbox_id===id);
    assert(row&&row.project_id===project&&row.template_revision_id===template&&row.name&&Date.parse(row.created_at));
    return row;
  };
  async function account(session){
    const {page}=session;
    await btn(page.locator("header"),"账户菜单").click();
    const data=await receipt(page,"GET",personal,()=>page.getByRole("menuitem",{name:"我的沙箱配置"}).click());
    await page.waitForURL(origin+"/sandboxes?view=defaults");
    metadata(data);
    return data;
  }
  async function store(session,data,body){
    const {page}=session;
    const role=session.actor.csrf_token?"password":"member";
    expectWrite(role,"PUT",personal,body);
    const result=await receipt(page,"PUT",personal,()=>btn(dialog(page),"保存个人配置").click());
    assert.equal(result.version,data.version+1);metadata(result);
    await expect(dialog(page)).toHaveCount(0);
    await expect(page.locator("main")).not.toContainText("[global]");
    mark("personal settings saved",{version:result.version,enabled:result.enabled,files:result.home_files.length,variables:result.variables.length});
    return result;
  }
  async function getLive(page,id){
    const response=await receipt(page,"GET",boxes+"/"+id+"/settings",async()=>{});
    assert(response.supported&&!response.nic_enabled&&response.outbound.mode==="disabled");
    metadata(response);
    return response;
  }
  const addVariables=async(d,values)=>{
    for(const [i,{name,value}] of values.entries()){
      await btn(d,"添加环境变量").click();
      await d.getByLabel("变量名 "+(i+1)).fill(name);
      await d.getByLabel("变量值 "+(i+1)).fill(value);
    }
  };
  async function settings(page,id,body){
    expectWrite("member","PATCH",boxes+"/"+id+"/settings",body);
    const fresh=await receipt(page,"PATCH",boxes+"/"+id+"/settings",()=>btn(dialog(page),"保存配置文件").click());
    metadata(fresh);
    assert(fresh.is_owner&&fresh.inherit_personal===body.inherit_personal);
    return fresh;
  }
  async function lifecycle(session,id){
    const {page}=session;
    const row=rowFor(session,id);
    await page.locator('a[href="/lifecycle"]').first().click();
    const entry=page.locator("main tbody tr").filter({has:page.locator('a[href="/sandboxes/'+id+'"]')});
    await expect(entry).toContainText(row.name);
    await expect(entry.locator('time[datetime="'+row.created_at+'"]:visible')).toHaveCount(1);
    await expect(entry.getByRole("link",{name:id,exact:true})).toBeVisible();
    mark("lifecycle name, ID and original creation time verified");
  }
  if(phase==="profile"){
    const actor=await login("member");
    const prior=rowFor(actor,old);
    assert(prior.is_owner&&prior.state==="STOPPED");
    const before=await account(actor);
    assert(before.enabled&&before.version===0);
    await logout(actor.page);
    const web=await login("password"), {page}=web, d=dialog(page);
    const current=await account(web);
    assert.deepEqual(before,current);
    await btn(page,"编辑个人配置").click();
    await btn(d,"添加 pip.conf").click();
    await d.getByLabel("配置内容 1").fill(pip);
    await btn(d,"添加 .gitconfig").click();
    await d.getByLabel("配置内容 2").fill(git);
    await addVariables(d,variables(initial));
    const data=await store(web,current,{enabled:true,home_files:files,variables:variables(initial)});
    assert(data.home_files.every(f=>expected.files[f.path]===f.sha256));
    await capture(page.locator("main [data-slot=card]").first(),"saved");
    save("expect.json",expected);
    await logout(page);
    return;
  }
  if(phase==="clear"){
    const who=await login("member"),{page}=who,d=dialog(page);
    const current=await account(who);
    // MCP may have paused and resumed this exact fixture profile between phases.
    const version=process.env.RUNISLE_UI_PERSONAL_VERSION??"2";
    assert(/^[1-9][0-9]*$/.test(version)&&Number.isSafeInteger(Number(version)));
    assert.equal(current.version,Number(version));
    assert.equal(current.enabled,true);
    assert.equal(current.home_files.length,files.length);
    assert.equal(current.variables.length,Object.keys(final).length);
    assert(current.home_files.every(f=>f.enabled)&&current.variables.every(v=>v.enabled));
    assert.deepEqual(Object.fromEntries(current.home_files.map(f=>[f.path,f.sha256])),expected.files);
    assert.deepEqual(Object.fromEntries(current.variables.map(v=>[v.name,v.sha256])),
      Object.fromEntries(Object.entries(final).map(([name,value])=>[name,hash(value)])));
    await btn(page,"编辑个人配置").click();
    for(let i=2;i>0;i--)await btn(d,"移除文件 "+i).click();
    for(let i=3;i>0;i--)await btn(d,"移除变量 "+i).click();
    await d.getByRole("checkbox",{name:/确认移除以下配置/}).click();
    await store(who,current,{enabled:true,home_files:[],variables:[]});
    await logout(page);
    return;
  }
  assert(load("profile.ok").at);
  if(phase==="create"||phase==="plan"){
    const who=await login("member"),{page}=who;
    for(const row of who.list.items)previous.add(row.sandbox_id);
    const mobile=phase==="plan";
    const id=await create(who,mobile,async d=>{
      await expect(d.getByRole("checkbox",{name:"自动继承我的沙箱配置"})).toBeChecked();
      await expect(d).toContainText(".gitconfig");
      if(!mobile)return {};
      await btn(d,"排除 .gitconfig").click();
      await addVariables(d,variables({LANG:"C"}));
      await expect(d).toContainText("本机覆盖");
      return {exclude_files:[".gitconfig"],variables:[{name:"LANG",value:"C"}]};
    });
    const live=await getLive(page,id);
    assert(live.is_owner&&live.inherit_personal&&revision(live)&&live.personal_version===(mobile?2:1));
    assert.deepEqual(live.exclude_files||[],mobile?[".gitconfig"]:[]);
    assert.equal((live.variables||[]).length,mobile?1:0);
    await expect(area(page)).toContainText("$HOME/.pip/pip.conf");
    await capture(area(page),mobile?"mobile":"defaults");
    await lifecycleAfterCreation(page,id);
    await logout(page);
    const second=await login("other");
    assert(!second.list.items.some(row=>row.sandbox_id===id));
    const other=await account(second);
    assert(!other.version&&!other.home_files.length&&!other.variables.length);
    await logout(second.page);
    mark("separate editor isolated",{mobile});
    return;
  }
  async function lifecycleAfterCreation(page,id){
    const detail=await receipt(page,"GET",boxes+"/"+id,()=>btn(page.locator("main"),"刷新").click());
    assert(detail.is_owner&&detail.sandbox_id===id&&detail.template_revision_id===template&&detail.project_id===project);
    save(phase+"-time.json",summary(detail));
    if(phase==="create")await lifecycle({page,list:{items:[detail]}},id);
  }
  if(phase==="mcpRead"){
    const ref=JSON.parse(fs.readFileSync(secure(process.env.RUNISLE_UI_MCP_HANDOFF),"utf8"));
    assert(ref.project_id===project&&ref.template_revision_id===template&&!owned.has(ref.sandbox_id)&&ref.sandbox_id!==old);
    assert(/^sandbox_[a-z0-9]+$/.test(ref.sandbox_id));
    owned.add(ref.sandbox_id);
    const who=await login("member"),id=ref.sandbox_id;
    assert(rowFor(who,id).is_owner);
    await openOwned(who,id);
    const live=await getLive(who.page,id);
    assert(live.is_owner&&live.inherit_personal&&revision(live));
    await expect(area(who.page)).toContainText("$HOME/.pip/pip.conf");
    await logout(who.page);
    mark("MCP sandbox visible to owner");
    return;
  }
  if(phase==="legacy"||phase==="legacyOff"){
    const start=phase==="legacy";
    owned.add(old);
    const who=await login("member"),{page}=who;
    assert(rowFor(who,old).is_owner);
    await openOwned(who,old);
    if(!start)await power(page,old,"stop");
    await state(page,old,"STOPPED");
    const before=await getLive(page,old);
    assert(!before.inherit_personal===start&&before.can_edit_files&&!before.home_files?.length&&!before.variables?.length);
    await btn(page,"编辑配置文件").click();
    await dialog(page).getByRole("checkbox",{name:"自动继承我的沙箱配置"}).click();
    await settings(page,old,{...base,inherit_personal:start});
    await power(page,old,"start");
    const applied=await getLive(page,old);
    assert(applied.inherit_personal===start);
    if(start)assert(revision(applied));
    else await power(page,old,"stop");
    mark("old template opt-in checked",{start});
    await logout(page);
    return;
  }
  const source=phase==="adminStart"||phase==="retire"?"create":"plan";
  const id=load(source+".json").sandbox_id;
  assert(owned.has(id)&&id!==old&&load(source+".ok").at);
  const verifyIdentity=session=>assert.deepEqual(summary(rowFor(session,id)),load(source+"-time.json"));
  if(phase==="retire"||phase==="retirePlan"){
    const admin=await login("admin");
    verifyIdentity(admin);
    await openOwned(admin,id);
    await power(admin.page,id,"remove");
    await logout(admin.page);
    return;
  }
  const who=await login("member"),{page}=who,d=dialog(page);
  verifyIdentity(who);
  if(phase==="restore"){
    await openOwned(who,id);
    await power(page,id,"stop");
    const current=await getLive(page,id);
    assert.deepEqual(current.exclude_files,[".gitconfig"]);
    assert.equal(current.variables[0].name,"LANG");
    await btn(page,"编辑配置文件").click();
    await btn(d,"恢复继承 .gitconfig").click();
    await btn(d,"移除变量 1").click();
    await d.getByRole("checkbox",{name:/确认移除以下配置/}).click();
    await settings(page,id,base);
    await power(page,id,"start");
    const fresh=await getLive(page,id);
    assert(revision(fresh)&&!fresh.variables?.length&&!fresh.exclude_files?.length);
    await logout(page);
    return;
  }
  assert(phase==="adminStart");
  const data=await account(who);
  assert.equal(data.version,1);
  const keep=({path,name,sha256})=>({...(path?{path}:{name}),sha256,enabled:true});
  const n=data.variables.findIndex(x=>x.name==="LANG");
  assert(n>=0&&data.variables[n].sha256===hash(initial.LANG));
  await btn(page,"编辑个人配置").click();
  await btn(d,"替换变量值").nth(n).click();
  await d.getByLabel("变量值 "+(n+1)).fill(final.LANG);
  await store(who,data,{enabled:true,home_files:data.home_files.map(keep),
    variables:data.variables.map((v,i)=>i===n?{name:v.name,value:final.LANG,enabled:true}:keep(v))});
  await page.getByRole("link",{name:"全部沙箱",exact:true}).click();
  await openOwned(who,id);
  const pending=await getLive(page,id);
  assert(pending.personal_version===2&&pending.applied_personal_version===1);
  await expect(area(page)).toContainText("下次启动应用最新版本");
  await power(page,id,"stop");
  await logout(page);
  const admin=await login("admin");
  verifyIdentity(admin);
  await openOwned(admin,id);
  const hidden=await getLive(admin.page,id);
  assert(!hidden.is_owner&&!hidden.can_edit_files&&!hidden.home_files?.length&&!hidden.variables?.length);
  await expect(area(admin.page)).not.toContainText(".gitconfig");
  await expect(btn(admin.page,"编辑配置文件")).toHaveCount(0);
  await power(admin.page,id,"start","admin");
  await logout(admin.page);
  const owner=await login("member");
  verifyIdentity(owner);
  await openOwned(owner,id);
  const booted=await getLive(owner.page,id);
  assert(booted.is_owner&&revision(booted)&&booted.personal_version===2);
  await lifecycle(owner,id);
  await logout(owner.page);
  mark("administrator started, owner settings retained and original creation time unchanged");
}
runSuite({phases,run});
