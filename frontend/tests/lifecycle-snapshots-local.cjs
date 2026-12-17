const {singleRows,scrollRow}=require("./single-row.cjs");
// Targeted offline browser checks. Never contacts the configured runtime or API origin.
const { chromium, expect } = require("@playwright/test");
const assert = require("node:assert/strict");
const { resolve } = require("node:path");
const origin = "https://console.invalid";
const dist = resolve(process.env.RUNISLE_UI_DIST || __dirname+"/../dist");
const api = "/api/v1", collection = api+"/sandbox-snapshots";
const time = delta=>new Date(Date.now()+delta*1000).toISOString();
const stamp="2026-11-06T07:00:00Z";
const budget = {inactivity_policy_enabled:true,server_time:time(0),idle_shutdown_seconds:1800,idle_delete_seconds:259200,
  last_activity_at:stamp,idle_shutdown_at:time(1800),idle_delete_at:time(259200),max_runtime_seconds:null};
const boxes=["构建验证","数据分析",""].map((name,i)=>({
  sandbox_id:"sandbox_"+String.fromCharCode(97+i).repeat(26),name,project_id:"project",state:i?"STOPPED":"RUNNING",
  provider_kind:"native_firecracker",provider_state:i?"stopped":"running",created_at:stamp,
  hard_expires_at:time(86400),runtime_budget:i?{...budget,idle_shutdown_at:null}:budget,
}));
const records=boxes.map(({sandbox_id,name},i)=>({
  snapshot_id:"snapshot_"+String.fromCharCode(100+i).repeat(26),name:i===2?"":i?"数据清洗前":"测试基线",
  sandbox_id,sandbox_name:name,project_id:"project",project_name:"开发环境",kind:"vm_full",state:i?"consumed":"ready",
  size_bytes:8388608,created_at:stamp,artifact_manifest_id:"internal",
}));
const ordinary=boxes.map((item,index)=>({...item,workspace_ids:[],name:index===2?" ":boxes[0].name,
  sandbox_id:index===1?"sandbox_"+"bd".repeat(36):item.sandbox_id}));
const detail=api+"/sandboxes/"+ordinary[1].sandbox_id;
let browser,error;
const button=(root,name)=>root.getByRole("button",{name,exact:true});
async function run(width){
  const page=await browser.newPage({viewport:{width,height:900},hasTouch:width===390,serviceWorkers:"block"});
  const main=page.locator("main"),dialog=page.getByRole("dialog");
  page.setDefaultTimeout(7000);
  const recordsForRun=records.map((r,i)=>({...r,can_reclaim:i===1,reclaim_state:"retained",
    reclaim_blocked_reason:i===0?"NOT_CONSUMED":i===2?"NO_PERMISSION":undefined}));
  const disposable=recordsForRun[1],keys=new Set();
  const detailSnapshot={...disposable,sandbox_id:ordinary[1].sandbox_id,snapshot_id:"snapshot_detail"};
  let active="snapshots", readiness=0, snapshots=0, result="list";
  page.on("pageerror",e=>{console.error(e.message.slice(0,140));error=true;});
  async function intercept(r){
    const req=r.request(),url=new URL(req.url()),p=url.pathname;
    assert.equal(url.origin,origin);
    const ok=(json,status=200)=>r.fulfill({json,status});
    if(req.method()==="DELETE"){
      const current=active==="snapshots"?disposable:detailSnapshot;
      assert.equal(p,api+"/sandboxes/"+current.sandbox_id+"/snapshots/"+current.snapshot_id);
      assert.equal(req.postData(),null);
      const headers=await req.allHeaders();
      const key=headers["idempotency-key"];
      assert(key&&!keys.has(key)&&!headers["if-match"]&&headers["x-csrf-token"]==="local"&&headers["x-runisle-console"]==="1");
      keys.add(key);
      if(keys.size===1){
        Object.assign(current,{reclaim_state:"failed",reclaim_error:"UNVERIFIED"});
        return ok({code:"SNAPSHOT_RECLAIM_FAILED",retryable:true},503);
      }
      if(keys.size===2){
        Object.assign(current,{reclaim_state:"reclaimed",can_reclaim:false,reclaim_blocked_reason:"RECLAIMED"});
        return ok(current);
      }
      assert.equal(keys.size,3);
      Object.assign(current,{can_reclaim:false,reclaim_blocked_reason:"IN_USE"});
      return ok({code:"SNAPSHOT_IN_USE"},409);
    }
    assert.equal(req.method(),"GET");
    if(/^\/assets\/[\w-]+\.(js|css)$/.test(p))return r.fulfill({path:dist+p});
    if(["/lifecycle","/snapshots","/sandboxes"].includes(p))return r.fulfill({path:dist+"/index.html"});
    if(p===api+"/auth/session")return ok({user_id:"local",tenant_id:"tenant",role:"member",username:"local",csrf_token:"local",must_change_password:false,expires_at:time(3600)});
    if(p===api+"/projects")return ok({items:[],next_cursor:null});
    if(p===api+"/tenants/tenant")return ok({name:"Local"});
    if(p===api+"/runtime-providers")return ok({items:[{template_revision_id:"test",provider_kind:"native_firecracker"}]});
    if(p===api+"/vm-images")return ok({items:[],next_cursor:null,available:true});
    if(p===detail+"/snapshots")return ok({items:[detailSnapshot],next_cursor:null});
    if(p===api+"/sandbox-artifacts/usage")return ok({used_bytes:0,reserved_bytes:0,quota_bytes:10737418240});
    if(p===api+"/sandbox-artifacts"||p===detail+"/events")return ok({items:[],next_cursor:null});
    if(p===detail)return ok(ordinary[1]);
    if(p===detail+"/settings")return ok({supported:false});
    if(p===detail+"/readiness")return ok({desired_state:"STOPPED",runtime_budget:ordinary[1].runtime_budget});
    if(p===collection||p===api+"/sandboxes"){
      const aggregate=p===collection;
      assert(aggregate===(active==="snapshots")&&url.searchParams.get("limit")==="25");
      if(aggregate)snapshots++;
      const cursor=url.searchParams.get("cursor");
      assert(!cursor||cursor==="page2");
      if(result==="error")return ok({code:"FORBIDDEN"},403);
      if(result==="empty")return ok({items:[],next_cursor:null});
      const items=aggregate?recordsForRun:active==="ordinary"?ordinary:boxes;
      return ok({items:cursor?items.slice(2):items.slice(0,2),next_cursor:cursor?null:"page2"});
    }
    if(p===api+"/sandboxes/"+boxes[0].sandbox_id+"/readiness"){
      readiness++;
      return ok({desired_state:"RUNNING",runtime_budget:budget,hard_expiry:{operation_id:"cleanup",state:"queued"}});
    }
    throw Error("unplanned route");
  }
  await page.route("**/*",r=>intercept(r).catch(e=>{console.error(new URL(r.request().url()).pathname,e.message.slice(0,140));error=true;return r.abort();}));
  async function layout(kind){
    assert(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth));
    await singleRows(main);
    if(process.env.RUNISLE_UI_SHOTS)await page.screenshot({path:resolve(process.env.RUNISLE_UI_SHOTS,"mock-"+kind+"-"+width+".png"),animations:"disabled"});
  }
  await page.goto(origin+"/snapshots");
  await expect(main.getByRole("combobox")).toHaveCount(0);
  for(const item of records.slice(0,2)){
    const row=main.getByRole("row").filter({hasText:item.snapshot_id});
    await expect(row).toContainText(item.sandbox_name);
    await expect(row).toContainText(item.state==="ready"?"未消费":"已消费");
    await expect(row.getByRole("link",{name:"打开沙箱"})).toHaveAttribute("href","/sandboxes/"+item.sandbox_id);
    await expect(row.locator("time")).toHaveAttribute("datetime",stamp);
  }
  await layout("snapshots");
  const confirm=page.getByRole("alertdialog");
  const consumed=main.getByRole("row").filter({hasText:disposable.snapshot_id});
  const triggerReclaim=button(consumed,"回收文件");
  if(width===390)await scrollRow(page,main.locator(".row-scroll"),triggerReclaim);
  await expect(main).toContainText("尚未消费");
  await expect(main).toContainText("实际磁盘占用未知");
  await triggerReclaim.click();
  for(const field of [disposable.name,disposable.snapshot_id,disposable.sandbox_id,disposable.project_id,"无法撤销","8,388,608"])
    await expect(confirm).toContainText(field);
  await layout("reclaim");
  await button(confirm,"取消").click();
  assert.equal(keys.size,0);
  await expect(triggerReclaim).toBeFocused();
  await triggerReclaim.click();
  if(width===390){
    const before=snapshots;
    await expect.poll(()=>snapshots,{timeout:8000}).toBeGreaterThan(before);
    await expect(confirm).toBeVisible();
  }
  await button(confirm,"确认回收").click();
  await expect(consumed).toContainText("回收失败");
  await expect(consumed).toContainText("文件状态未核实");
  await button(consumed,"重试回收").click();
  await button(confirm,"确认回收").click();
  await expect(consumed).toContainText("文件已回收");
  await expect(consumed).toContainText("已消费");
  await expect(consumed.getByRole("button")).toHaveCount(0);
  assert.equal(keys.size,2);
  await layout("reclaimed");
  await button(main,"下一页").click();
  await expect(main).toContainText(records[2].snapshot_id);
  await expect(main).toContainText("需要本人及项目写权限");
  await expect(button(main,"回收文件")).toHaveCount(0);
  await button(main,"上一页").click();
  await expect(main).toContainText(records[0].snapshot_id);
  result="empty";
  await button(main,"刷新").click();
  await expect(main).toContainText("当前页没有可见的虚拟机快照");
  result="error";
  await button(main,"刷新").click();
  await expect(button(main,"重试")).toBeVisible();
  result="list";
  await button(main,"重试").click();
  await expect(main).toContainText(records[0].snapshot_id);
  active="lifecycle";
  await page.goto(origin+"/lifecycle");
  const row=main.getByRole("row").filter({hasText:boxes[0].sandbox_id});
  await expect(row.locator("td").nth(0)).toHaveText(/构建验证/);
  await expect(row.locator("td").nth(0)).not.toContainText(boxes[0].sandbox_id);
  await expect(row.locator("td").nth(1).getByRole("link")).toHaveAttribute("href","/sandboxes/"+boxes[0].sandbox_id);
  await expect(row.locator("td").nth(2).locator("time")).toHaveAttribute("datetime",stamp);
  await expect(main.locator("[data-slot=card]")).toHaveCount(0);
  assert.equal(readiness,0);
  await layout("lifecycle");
  const trigger=button(row,"查看策略");
  if(width===390)await scrollRow(page,main.locator("[data-slot=table-container]"),trigger);
  await trigger.focus();await page.keyboard.press("Enter");
  await expect(dialog).toContainText(boxes[0].name);
  await expect(dialog).toContainText(boxes[0].sandbox_id);
  await expect(dialog.getByRole("link",{name:"管理此沙箱"})).toHaveAttribute("href","/sandboxes/"+boxes[0].sandbox_id);
  await expect(dialog.getByRole("link",{name:"cleanup"})).toHaveAttribute("href","/operations/cleanup");
  await expect(dialog).toContainText("最近有效使用");
  await layout("dialog");
  if(width===1440)await expect.poll(()=>readiness,{timeout:8000}).toBeGreaterThan(1);
  await page.keyboard.press("Escape");
  await expect(dialog).toHaveCount(0);
  await expect(trigger).toBeFocused();
  await trigger.click();await button(dialog,"关闭").click();await expect(trigger).toBeFocused();
  await button(main,"下一页").click();
  await expect(main).toContainText("未命名沙箱");
  await button(main,"上一页").click();
  await expect(trigger).toBeVisible();
  await expect(dialog).toHaveCount(0);
  active="ordinary";
  for(const en of [false,true]){
    await page.evaluate(en=>localStorage.setItem("runisle.language",en?"en":"zh-CN"),en);
    await page.goto(origin+"/sandboxes");
    const rowFor=item=>main.getByRole("row").filter({hasText:item.sandbox_id});
    const inspect=async item=>{
      const row=rowFor(item),name=row.locator("td").nth(0),id=row.locator("td").nth(1);
      await expect(name).toContainText(item.name.trim()||(en?"Unnamed sandbox":"未命名沙箱"));
      await expect(name).not.toContainText(item.sandbox_id);
      await expect(name.getByRole("link")).toHaveText(item.name.trim()||(en?"Unnamed sandbox":"未命名沙箱"));
      await expect(name.getByRole("link")).toHaveAttribute("href","/sandboxes/"+item.sandbox_id);
      await expect(row.getByRole("link")).toHaveCount(2);
      await expect(id.getByRole("link")).toHaveText(item.sandbox_id);
      await expect(id.getByRole("link")).toHaveAttribute("href","/sandboxes/"+item.sandbox_id);
      const labels=[en?"Sandbox name":"沙箱名称",en?"Sandbox ID":"沙箱 ID",en?"Created":"创建时间"];
      for(const [i,label] of labels.entries()){
        const key=main.getByRole("columnheader",{name:label,exact:true});
        await expect(key).toBeVisible();
      }
    };
    for(const item of ordinary.slice(0,2))await inspect(item);
    await expect(button(main,en?"Create sandbox":"新建沙箱")).toBeVisible();
    await expect(main.getByRole("link",{name:en?"My artifacts":"我的产物"})).toBeVisible();
    await expect(button(main,en?"View policy":"查看策略")).toHaveCount(0);
    await layout(en?"sandboxes-en":"sandboxes-zh");
    const refresh=page.waitForResponse(r=>new URL(r.url()).pathname===api+"/sandboxes");
    await refresh;
    await inspect(ordinary[1]);
    await button(main,en?"Next":"下一页").click();
    await inspect(ordinary[2]);
    await button(main,en?"Previous":"上一页").click();
    const response=page.waitForResponse(r=>new URL(r.url()).pathname===detail);
    await rowFor(ordinary[1]).locator("td").nth(1).getByRole("link").click();
    assert.equal((await (await response).json()).sandbox_id,ordinary[1].sandbox_id);
    await page.waitForURL(origin+detail.slice(api.length));
    await expect(main.getByRole("heading",{name:en?"Sandbox details":"沙箱详情"})).toBeVisible();
    const entry=main.getByRole("listitem").filter({hasText:detailSnapshot.snapshot_id});
    if(!en){
      await button(entry,"回收文件").click();
      await expect(confirm).toContainText(detailSnapshot.sandbox_id);
      await button(confirm,"确认回收").click();
    }
    await expect(entry).toContainText(en?"In use or operation pending":"仍被引用");
    await expect(entry.getByRole("button")).toHaveCount(0);
    await singleRows(entry.locator("../.."));
    assert.equal(keys.size,3);
  }
  active="snapshots";
  Object.assign(disposable,{can_reclaim:false,reclaim_state:"reclaiming",reclaim_blocked_reason:"RECLAIMING"});
  await page.goto(origin+"/snapshots");
  await expect(consumed).toContainText("Reclaiming");
  await expect(consumed.getByRole("button")).toHaveCount(0);
  Object.assign(disposable,{reclaim_state:"retained",reclaim_blocked_reason:"HOST_UNAVAILABLE"});
  await button(main,"Refresh").click();
  await expect(consumed).toContainText("Host unavailable");
  Object.assign(disposable,{can_reclaim:true,reclaim_blocked_reason:undefined});
  await button(main,"Refresh").click();
  await button(consumed,"Reclaim files").click();
  await expect(confirm).toContainText("Permanently remove");
  Object.assign(disposable,{can_reclaim:false,reclaim_blocked_reason:"IN_USE"});
  await expect(button(confirm,"Confirm reclaim")).toBeDisabled({timeout:8000});
  await button(confirm,"Cancel").click();
  await expect(consumed.getByRole("button")).toHaveCount(0);
  await layout("snapshots-en");
  assert.equal(keys.size,3);
  assert(!error);
  console.log(JSON.stringify({width,reclaimAttempts:keys.size,result:"passed",snapshots,readiness}));
  await page.close();
}
(async()=>{
  browser=await chromium.launch({headless:true});
  for(const width of [1440,390])await run(width);
})().catch(e=>{
  console.error(e.message.slice(0,520),e.stack.match(/lifecycle-snapshots-local.cjs:\d+/g));
  process.exitCode=1;
}).finally(()=>browser?.close());
