const {singleRows}=require("./single-row.cjs");
// Both the offline fixture and the read-only HTTPS exercise use these routes.
const {expect}=require("@playwright/test");
const assert=require("node:assert/strict");
function cases(project){
  const base="/projects/"+project;
  return [
    ["/sandboxes","沙箱列表","Sandbox list","/sandboxes"],
    ["/projects","项目列表","Project list","/projects"],
    ["/operations","活动队列","Activity queue","/events"],
    ["/hosts","节点列表","Host list","/hosts"],
    ["/volumes","磁盘清单","Disk inventory","/volumes"],
    ["/users","租户成员","Tenant members","/users"],
    ["/api-keys","访问凭证","Access credentials","/api-keys"],
    ["/audit","租户事件","Tenant events","/audit-logs"],
    ["/image-catalog","可见镜像","Visible images","/vm-images"],
    ["/environment-profiles","配置列表","Profiles","/environment-profiles"],
    [base+"/environments","任务绑定","Task bindings",base+"/environment-bindings"],
    [base+"/environment-history","环境使用历史","Environment history",base+"/environment-history"],
    ["/sandboxes?view=artifacts","已导出产物","Exported artifacts","/sandbox-artifacts"],
    ["/sandboxes?view=repository-access","SSH 只读授权","Read-only SSH grants","/me/repository-access"],
    ["/network-policies","运行中的沙箱","Running sandboxes","/sandboxes"],
  ];
}
async function layout(page,entry,en=false,admin=true){
  const [path,zh,english]=entry;
  const main=page.locator("main"),name=en?english:zh;
  const section=main.getByRole("region",{name,exact:true});
  await expect(main.locator("h1")).toHaveCount(1);
  await expect(section).toBeVisible();
  await expect(section.locator('[data-slot="card"]')).toHaveCount(0);
  await expect(main.locator('[data-slot="card"]')).toHaveCount(path==="/network-policies"&&admin?2:0);
  if(path==="/network-policies")await expect(section.getByRole("heading",{name})).toBeVisible();
  else await expect(main.getByRole("heading",{name,exact:true})).toHaveCount(0);
  await expect(section.locator('[aria-busy="true"]')).toHaveCount(0);
  await expect(section.getByRole("alert")).toHaveCount(0);
  await page.evaluate(()=>document.fonts.ready.then(()=>true));
  assert(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth+1));
  assert(await section.evaluate(el=>el.scrollWidth<=el.clientWidth+1));
  await singleRows(section);
  const tools=main.locator("h1").locator("../..").locator(":scope > .page-tools");
  if(await tools.count())assert(await tools.evaluate(el=>{
    const right=el.parentElement.getBoundingClientRect().right;
    return !el.children.length||Math.abs(el.getBoundingClientRect().right-right)<=2;
  }));
  return section;
}
module.exports={cases,layout};
