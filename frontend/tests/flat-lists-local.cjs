// Self-contained fixtures. All HTTP requests are intercepted and writes rejected.
const {chromium,expect}=require("@playwright/test");
const assert=require("node:assert/strict");
const {resolve}=require("node:path");
const {cases,layout}=require("./flat-lists.cjs");
const dist=resolve(process.env.RUNISLE_UI_DIST||__dirname+"/../dist");
const shots=process.env.RUNISLE_UI_SHOTS,origin="https://console.invalid",api="/api/v1";
const project={project_id:"example",name:"Data Lab",project_kind:"empty",state:"active",version:3};
const rows=cases(project.project_id);
const now=new Date().toISOString(),expiry=new Date(Date.now()+86400000).toISOString();
const box={sandbox_id:"sandbox_example_alpha",name:"Data Lab",provider_kind:"native_firecracker",project_id:project.project_id,
  hard_expires_at:expiry,state:"RUNNING",provider_state:"running",workspace_ids:[],created_at:now,is_owner:true};
const profile={profile_id:"config",name:"Python 3.12",profile_revision_id:"config_1",revision_number:1,state:"active",spec:{selection:{mode:"auto"}}};
const context={scope:{kind:"project"},task_kind:"develop",role:"workspace"};
const list=(...items)=>({items,next_cursor:null});
const fixtures={
 "/tenants/example":{name:"Example"},"/projects/example":project,"/projects/example/access":{...project,can_write:true,items:[]},
 "/runtime-providers":list({template_revision_id:"native",provider_kind:"native_firecracker"}),
 "/outbound-policies":list(
   {outbound_policy_id:"outpol_public",name:"Public outbound",description:"",outbound:{mode:"business",allow:[],deny:[]},scope:"shared",built_in:true,version:1,reference_count:0},
   {outbound_policy_id:"outpol_offline",name:"Offline",description:"",outbound:{mode:"disabled",allow:[],deny:[]},scope:"shared",built_in:true,version:1,reference_count:0},
 ),
 "/sandboxes":list(box),"/sandboxes/sandbox_example_alpha":box,
 "/events":list({kind:"operation.finished",operation_id:"op_test",sequence:1,state:"succeeded",created_at:now}),
 "/hosts":list({host_id:"host_test",health:"online",scheduling:"active",reserved_guests:1,capacity:{active_guests:1,guest_slots:3},last_heartbeat_at:now}),
 "/volumes":{...list({volume_id:"vol_test",name:"Data",size_mb:512,state:"available",generation:1,fencing_epoch:1,retain_until:expiry,version:1,storage_profile_id:"local"}),storage_profiles:["local"]},
 "/users":list({user_id:"user_demo",name:"Demo",role:"member",version:1,artifact_quota_bytes:10737418240}),
 "/api-keys":list({name:"Example",api_key_id:"example",prefix:"demo",user_id:"user_demo",role:"member",user_name:"Demo",state:"active",created_at:now,expires_at:expiry}),
 "/audit-logs":list({action:"project.create",actor_id:"Demo",resource_id:"example",outcome:"success",request_id:"demo",created_at:now}),
 "/image-catalog":list(),"/vm-images":{...list({template_revision_id:"vmimg_demo",updated_at:now,image_id:"demo",name:"Python",revision_number:1,state:"published",kind:"base",tags:["data"],is_current:true,actions:[],platform:{os:"Linux",architecture:"x86_64"}}),available:true},
 "/vm-images/import-options":{tenant_remaining_bytes:1073741824,reservation_available_bytes:1073741824,kernels:[]},
 "/environment-profiles":list(profile),
 "/projects/example/environment-bindings":{...list({...context,...profile,binding_id:"binding",policy:{selection:"auto"},created_at:now}),bindings_version:1},
 "/projects/example/environment-history":list({history_id:"history",environment_context:context,recorded_at:now,outcome:"resolved"}),
 "/sandbox-artifacts":list({artifact_id:"example",filename:"result.csv",sandbox_id:box.sandbox_id,project_id:"example",sha256:"a".repeat(64),size_bytes:44,created_at:now,expires_at:null}),
 "/sandbox-artifacts/usage":{used_bytes:44,reserved_bytes:0,quota_bytes:10737418240},
 "/me/repository-access":{available:true,items:[]},
};
let browser,stage,failed;
async function run(width,en){
 const page=await browser.newPage({viewport:{width,height:940},serviceWorkers:"block"});
 const main=page.locator("main");
 page.setDefaultTimeout(5000);
 let role="admin",catalogCalls=0,applied=false,retry=false;
 page.on("pageerror",e=>{failed=e;console.error(e.message.slice(0,120));});
 await page.addInitScript(en=>localStorage.setItem("runisle.language",en?"en":"zh-CN"),en);
 await page.route("**/*",async r=>{
   const req=r.request(),url=new URL(req.url()),p=url.pathname;
   if(req.method()==="GET"&&url.origin===origin){
     if(/^\/assets\/[\w.-]+\.(js|css)$/.test(p))return r.fulfill({path:dist+p});
     if(rows.some(([link])=>link.split("?")[0]===p))return r.fulfill({path:dist+"/index.html"});
     const key=p.slice(api.length);
     if(p===api+"/auth/session")return r.fulfill({json:{user_id:"demo",role,tenant_id:"example",expires_at:expiry,csrf_token:"test",username:"Demo",must_change_password:false}});
     if(p===api+"/projects"){
       const search=url.searchParams.get("name");
       if(search)applied=search==="unmatched";
       const next=url.searchParams.get("cursor");
       return r.fulfill({json:search?list():next?list({...project,name:"Studio",project_id:"next"}):{...list(project),next_cursor:"next"}});
     }
     if(p===api+"/vm-images")catalogCalls++;
     if(p===api+"/audit-logs"&&retry){retry=false;return r.fulfill({status:403,json:{code:"FORBIDDEN"}});}
     if(p.startsWith(api+"/")&&Object.hasOwn(fixtures,key))return r.fulfill({json:fixtures[key]});
   }
   failed=Error("unexpected "+p);console.error(failed.message);return r.abort();
 });
 for(const [i,entry] of rows.entries()){
   const [path,,,endpoint]=entry;
   stage={path,width,en};
   await Promise.all([page.waitForResponse(r=>new URL(r.url()).pathname===api+endpoint),page.goto(origin+path)]);
   const section=await layout(page,entry,en);
   const b=name=>main.getByRole("button",{name,exact:true});
   if(path.includes("repository-access"))await expect(b(en?"Add repository access":"新增仓库授权")).toBeEnabled();
   else await expect(section.locator("tbody tr,li").first()).toBeVisible();
   if(path==="/image-catalog")await expect(b(en?"Import VM image":"导入虚拟机镜像")).toBeVisible();
   if(shots)await page.screenshot({path:resolve(shots,"flat-"+i+"-"+width+"-"+(en?"en":"zh")+".png"),animations:"disabled"});
   if(path==="/projects"){
     await b(en?"Next":"下一页").click();await expect(section).toContainText("Studio");

     await main.getByRole("searchbox").fill("unmatched");await page.keyboard.press("Enter");
     await expect(section).toContainText(en?"No projects match":"没有符合筛选条件");assert(applied);
     await expect(b(en?"Previous":"上一页")).toHaveCount(0);
     await main.getByRole("searchbox").fill("");await b(en?"Search":"搜索").click();
     await expect(section).toContainText(project.name);
   }
   if(path==="/image-catalog"){
     const search=main.getByRole("searchbox");
     await search.fill("unmatched");
     await expect(section).toContainText(en?"No images match":"没有符合条件的镜像");
     await b(en?"Clear filters":"清除筛选").click();
     await expect(section).toContainText("Python");
     const before=catalogCalls;await b(en?"Refresh catalog":"刷新镜像目录").click();
     await expect.poll(()=>catalogCalls).toBeGreaterThan(before);
   }
   if(path==="/operations"){
     const tabs=section.getByRole("tab");
     await tabs.first().focus();await page.keyboard.press("ArrowRight");
     await expect(tabs.nth(1)).toHaveAttribute("aria-selected","true");
     await expect(section.locator("tbody tr")).toHaveCount(0);
     await page.keyboard.press("ArrowLeft");
     await expect(section.locator("tbody tr")).toHaveCount(1);
   }
   if(path==="/volumes"){
     await b("Data").click();await expect(main.locator('[data-slot="card"]')).toHaveCount(1);
   }
   if(path==="/audit"){
     retry=true;await page.reload();await b(en?"Try again":"重试").click();await expect(section).toContainText("project.create");
   }
   if(failed)throw failed;
 }
 role="viewer";
 await page.goto(origin+"/sandboxes");
 await expect(main.locator("tbody")).toBeVisible();
 await expect(main.getByRole("button",{name:en?"Create sandbox":"新建沙箱"})).toHaveCount(0);
 await page.goto(origin+"/users");
 await expect(main.getByRole("table")).toHaveCount(0);
 console.log(JSON.stringify({width,language:en?"en":"zh",lists:rows.length,passed:true}));
 await page.close();
}
(async()=>{
 browser=await chromium.launch({args:["--disable-background-networking","--host-resolver-rules=MAP * ~NOTFOUND"]});
 for (const width of [390,1440])for(const en of [false,true])await run(width,en);
 if(failed)throw failed;
})().catch(e=>{console.error(stage,e.message.slice(0,450),e.stack.match(/flat-lists[\w-]*.cjs:\d+/g));process.exitCode=1}).finally(()=>browser?.close());
