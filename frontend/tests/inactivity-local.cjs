// Targeted production bundle checks. Every request stays inside this fixture.
const {singleRows}=require("./single-row.cjs");
const assert = require("node:assert/strict");
const { chromium, expect } = require("@playwright/test");
const { resolve } = require("node:path");
const origin = "https://console.invalid", dist = resolve(process.env.RUNISLE_UI_DIST || __dirname+"/../dist");
const base = "/api/v1/sandboxes/test";
const at = seconds => new Date(start + seconds * 1000).toISOString();
const start = Date.now() + 3600000;
const budget = {
  inactivity_policy_enabled:true,can_manage_inactivity:true,idle_shutdown_seconds:1800,idle_delete_seconds:259200,
  max_runtime_seconds:7200, idle_timeout_seconds:null,idle_action:null, running_elapsed_seconds:60,
  runtime_limit_at:at(7140),last_activity_at:at(-60), idle_deadline_at:null, server_time:at(0),
};
const item={name:"Lifecycle example",created_at:"2026-01-09T04:11:30Z",sandbox_id:"test",project_id:"project",workspace_ids:[],state:"RUNNING",provider_kind:"native_firecracker",
  template_revision_id:"native",runtime_instance_id:"runtime",hard_expires_at:at(86400),version:1,runtime_budget:budget};
let browser, failure, creates=0, patches=0, role="member";
const btn = (p,name)=>p.getByRole("button",{name,exact:true});
const check = (p,name)=>p.getByRole("checkbox",{name,exact:true});
const dialog = page=>page.getByRole("dialog");
const keys = new Set();
async function route(r){
  const req=r.request(),url=new URL(req.url()),path=url.pathname;
  const ok=(json,status=200)=>r.fulfill({json,status});
  assert.equal(url.origin,origin);
  if(req.method()==="GET"){
    if(/^\/assets\/[\w-]+\.(js|css)$/.test(path))return r.fulfill({path:dist+path});
    if(["/sandboxes/test","/lifecycle","/sandboxes","/image-catalog"].includes(path))return r.fulfill({path:dist+"/index.html"});
    if(path==="/api/v1/me/guest-settings")return ok({enabled:true,version:0,home_files:[],variables:[]});
    if(path==="/api/v1/auth/session")return ok({user_id:"local",tenant_id:"tenant",role,username:"local",csrf_token:"local",must_change_password:false,expires_at:at(120)});
    if(path==="/api/v1/tenants/tenant")return ok({name:"Local"});
    if(path==="/api/v1/sandboxes")return ok({items:[item],next_cursor:null});
    if(path==="/api/v1/projects")return ok({items:[{name:"Local project",state:"active",project_id:"project",project_revision_manifest_id:"rev"}]});
    if(path==="/api/v1/projects/project/access")return ok({project_id:"project",state:"active",can_write:true,items:[]});
    if(path==="/api/v1/projects/project/outbound")return ok({version:0,enabled:true,can_manage:true,outbound_policy_id:"outpol_public",outbound:{mode:"business",allow:[],deny:[]},affected_count:0,pending_count:0});
    if(path==="/api/v1/outbound-policies")return ok({items:[
      {outbound_policy_id:"outpol_public",name:"Public outbound",description:"",outbound:{mode:"business",allow:[],deny:[]},scope:"shared",built_in:true,version:1},
      {outbound_policy_id:"outpol_offline",name:"Offline",description:"",outbound:{mode:"disabled",allow:[],deny:[]},scope:"shared",built_in:true,version:1},
    ],next_cursor:null});
    if(path==="/api/v1/runtime-providers")return ok({items:[{template_revision_id:"native",provider_kind:"native_firecracker",supported_idle_actions:["stop"]}]});
    if(path==="/api/v1/image-catalog"||path==="/api/v1/vm-images")return ok({items:[],available:true});
    if(path==="/api/v1/operations/op")return ok({operation_id:"op",state:"succeeded",resource_id:"test"});
    if(path==="/api/v1/workspaces/copy")return ok({workspace_id:"copy",project_id:"project",name:"Checkpoint example",last_checkpoint_id:"latest",save_state:"ready",version:1});
    if(path==="/api/v1/workspaces/copy/checkpoints")return ok({items:[{checkpoint_id:"cp_"+"f".repeat(60),checkpoint_generation:1,created_at:at(-100)}]});
    if(path==="/api/v1/workspaces/copy/storage")return ok({capabilities:[],available:false,attachment_state:"detached"});
    if(path===base)return ok(item);
    if(path===base+"/settings")return ok({supported:false});
    if(path===base+"/readiness")return ok({desired_state:item.state,runtime_budget:budget,supported_power_actions:["start","stop"],supported_idle_actions:["stop"],delete_at:item.delete_at});
    if(path==="/api/v1/sandbox-artifacts/usage")return ok({used_bytes:0,reserved_bytes:0,quota_bytes:10737418240});
    if(["/api/v1/sandbox-artifacts",base+"/snapshots",base+"/events"].includes(path))return ok({items:[],next_cursor:null});
  }
  if(req.method()==="POST"){
    const data=req.postDataJSON();
    assert.equal(data.project_id,"project");
    if(path==="/api/v1/vm-images/recommend")return ok({status:"resolved",plan_id:"plan",candidates:[]});
    assert.equal(path,"/api/v1/sandboxes");
    if(++creates===1)assert.deepEqual(data,{project_id:"project",name:"default",template_id:"native",outbound_policy_id:"outpol_public"});
    else assert.deepEqual(data,{project_id:"project",name:"plan",plan_id:"plan",outbound_policy_id:"outpol_public",lifecycle_policy:{idle_shutdown_seconds:null,idle_delete_seconds:35}});
    return ok({operation_id:"op",state:"succeeded",resource_id:"test"},202);
  }
  assert(req.method()==="PATCH"&&path===base+"/lifecycle-policy");
  const h=await req.allHeaders();
  assert.equal(h["if-match"],JSON.stringify(String(item.version)));
  assert(h["x-csrf-token"]==="local"&&h["idempotency-key"]&&!keys.has(h["idempotency-key"]));
  keys.add(h["idempotency-key"]);
  const policy=req.postDataJSON().policy;
  patches++;item.version++;
  if(patches===1)return ok({code:"STALE_VERSION"},409);
  const changes=[{idle_shutdown_seconds:null},{idle_shutdown_seconds:1800},{idle_delete_seconds:null},{idle_delete_seconds:259200},{max_runtime_seconds:9000},{idle_shutdown_seconds:1800,idle_delete_seconds:259200}];
  assert.deepEqual(policy,changes[patches-2]);
  Object.assign(budget,policy);
  if(patches===7)Object.assign(budget,{inactivity_policy_enabled:true,idle_timeout_seconds:null,idle_action:null});
  return ok(item);
}
async function main(){
  assert(process.env.HOME.startsWith("/dev/shm/")&&process.env.TMPDIR.startsWith("/dev/shm/"));
  browser=await chromium.launch({args:["--disable-background-networking","--host-resolver-rules=MAP * ~NOTFOUND"]});
  const page=await browser.newPage({locale:"zh-CN",serviceWorkers:"block",viewport:{width:390,height:844}});
  page.setDefaultTimeout(7000);
  page.on("pageerror",e=>{failure=e});
  await page.route("**/*",r=>route(r).catch(e=>{failure=e;return r.abort()}));
  const main=page.locator("main");
  const edit=async()=>{
    await btn(main,"编辑闲置策略").click();
    await expect(dialog(page)).toBeVisible();
    assert(await dialog(page).evaluate(node=>node.scrollWidth<=node.clientWidth+1));
  };
  const save=()=>btn(dialog(page),"保存闲置策略").click();
  item.workspace_ids=["copy"];
  await page.goto(origin+"/sandboxes/test");
  const stop=btn(main.locator("h1").locator("../.."),"停止沙箱");
  await expect(stop).toHaveCount(1);
  await stop.click();await expect(dialog(page)).toBeVisible();await page.keyboard.press("Escape");
  await expect(stop).toBeFocused();
  await btn(main,"保存历史").click();
  await btn(main,"选择检查点").click();
  await expect(btn(main,"当前选择")).toHaveAttribute("aria-pressed","true");
  await singleRows(main);
  assert(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth));
  item.workspace_ids=[];
  await page.reload();
  await edit();
  const d=dialog(page);
  await d.getByLabel("闲置删除时长").fill("0");
  await expect(btn(d,"保存闲置策略")).toBeDisabled();
  await btn(d,"闲置删除 · 恢复默认").click();
  await d.getByLabel("闲置关机时长").fill("4320");
  await expect(d.getByRole("alert")).toContainText("必须大于");
  await btn(d,"取消").click();
  for(const name of ["闲置关机","闲置删除"]){
    await edit();
    await check(d,name).click();
    await save();
    if(name==="闲置关机"){
      await btn(d,"刷新版本").click();
      await expect(check(d,name)).not.toBeChecked();
      await save();
    }
    await expect(d).toHaveCount(0);
    await edit();
    await btn(d,name+" · 恢复默认").click();
    await save();
    await expect(d).toHaveCount(0);
  }
  await btn(main,"编辑运行预算").click();
  await expect(d.getByLabel("空闲超时秒数")).toHaveCount(0);
  await d.getByLabel("最大累计运行秒数").fill("9000");
  await btn(d,"保存运行预算").click();
  await expect(d).toHaveCount(0);
  assert.equal(patches,6);
  item.delete_at=at(45);
  role="admin";
  await page.goto(origin+"/lifecycle");
  await expect(main.getByText(item.name,{exact:true})).toBeVisible();
  await expect(main.locator('time[datetime="'+item.created_at+'"]:visible')).toHaveCount(1);
  await expect(main.getByRole('link',{name:"test",exact:true})).toHaveAttribute("href","/sandboxes/test");
  await expect(main).toContainText("剩余 00:00:");
  await expect(main).toContainText("定时删除");
  const value=await main.getByText(/剩余/).innerText();
  await expect(main.getByText(/剩余/)).not.toHaveText(value);
  await btn(main,"查看策略").click();
  await expect(d).toContainText("最近有效使用");
  await page.goto(origin+"/sandboxes/test");
  await expect(btn(main,"取消定时删除")).toBeEnabled();
  const next=main.getByText("下一动作",{exact:true}).locator("..").locator("strong");
  async function collision(expected){
    await page.goto(origin+"/sandboxes/test");
    await expect(next).toHaveText(expected);
  }
  budget.idle_shutdown_at=at(-120);
  budget.runtime_limit_at=at(-90);
  item.hard_expires_at=at(-60);
  budget.idle_delete_at=at(-30);
  item.delete_at=at(-10);
  await collision("定时删除");
  delete item.delete_at;
  await collision("闲置删除");
  budget.active_execution=true;
  await collision("硬期限强停");
  item.hard_expires_at=at(86400);
  await collision("预算到期强停");
  item.hard_expires_at=at(-60);
  budget.active_execution=false;
  budget.idle_delete_at=at(300);
  await collision("硬期限强停");
  item.hard_expires_at=at(86400);
  await collision("预算到期强停");
  budget.runtime_limit_at=at(7140);
  await collision("闲置关机");
  budget.idle_shutdown_at=null;
  item.state="STOPPED";
  delete item.delete_at;
  await page.goto(origin+"/sandboxes/test");
  await edit();
  await check(d,"闲置关机").click();
  await d.getByLabel("闲置删除单位").click();
  await page.getByRole("option",{name:"秒",exact:true}).click();
  await d.getByLabel("闲置删除时长").fill("10");
  await expect(d).toContainText("可能立即删除");
  await btn(d,"取消").click();
  role="member";budget.can_manage_inactivity=false;
  await page.goto(origin+"/sandboxes/test");
  await expect(main).toContainText("最近有效使用");
  await expect(btn(main,"编辑闲置策略")).toHaveCount(0);
  await expect(btn(main,"删除沙箱")).toHaveCount(0);
  await page.setViewportSize({width:1440,height:900});
  await page.evaluate(()=>{localStorage.setItem("runisle.language","en");localStorage.setItem("runisle.theme","dark")});
  item.state="RUNNING";budget.active_execution=true;budget.idle_shutdown_at=at(-120);
  await page.goto(origin+"/sandboxes/test");
  await expect(main).toContainText("Task running");
  await expect(main).toContainText("Runtime budget stop");
  budget.inactivity_policy_enabled=false;budget.idle_timeout_seconds=30;budget.idle_action="stop";
  await page.goto(origin+"/sandboxes/test");
  await expect(main).toContainText("Runtime and idle policy");
  await expect(btn(main,"Edit inactivity policy")).toHaveCount(0);
  await expect(btn(main,"Restore both default timers")).toHaveCount(0);
  budget.inactivity_policy_available=true;budget.can_manage_inactivity=true;
  budget.idle_action="delete";
  await page.goto(origin+"/sandboxes/test");
  await expect(btn(main,"Edit runtime budget")).toBeVisible();
  await expect(btn(main,"Restore both default timers")).toHaveCount(0);
  budget.idle_action="stop";
  await page.goto(origin+"/sandboxes/test");
  await btn(main,"Restore both default timers").click();
  await btn(d,"Confirm default timers").click();
  await expect(btn(main,"Edit inactivity policy")).toBeEnabled();
  assert.equal(patches,7);
  await page.evaluate(()=>localStorage.setItem("runisle.language","zh-CN"));
  const pick=async (locator,name)=>{
    await locator.click();
    await page.getByRole("option",{name,exact:true}).click();
  };
  for(const plan of [false,true]){
    await page.goto(origin+(plan?"/image-catalog?view=vm":"/sandboxes"));
    await btn(page,plan?"按任务匹配镜像":"新建沙箱").click();
    await d.getByLabel("沙箱名称").fill(plan?"plan":"default");
    await pick(d.getByRole("combobox").first(),"Local project");
    if(plan){
      await d.getByLabel("任务描述").fill("Local arithmetic");
      await btn(d,"匹配镜像").click();
      await check(d,"闲置关机").click();
      await pick(d.getByLabel("闲置删除单位"),"秒");
      await d.getByLabel("闲置删除时长").fill("35");
    }else{
      await pick(d.getByRole("combobox").nth(1),"native");
      await expect(d.getByLabel("闲置关机时长")).toHaveValue("30");
      await expect(d.getByLabel("闲置删除时长")).toHaveValue("72");
    }
    await btn(d,plan?"使用计划创建沙箱":"新建沙箱").click();
    await page.waitForURL(origin+"/sandboxes/test");
  }
  assert.equal(creates,2);
  if(failure)throw failure;
  console.log("PASS simulated",browser.version(),"390/1440, stale, omission, null, reset, budget, schedule, clock, stopped, access, legacy, both create paths");
}
main().catch(e=>{console.error(failure||e);process.exitCode=1}).finally(()=>browser?.close());
