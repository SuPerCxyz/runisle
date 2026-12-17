const assert=require("node:assert/strict");
const {expect}=require("@playwright/test");
async function singleRows(scope){
  for(const list of await scope.locator(".row-scroll,.record-list").all()){
    await expect(list).toHaveAttribute("tabindex","0");
    if(await list.locator(":scope > table").count()){
      const headers=list.locator("thead th");
      assert(await headers.count()>0);
      for(const field of await headers.all())await expect(field).toBeVisible();
    }
    // Measure the rendered text, including separate block children within a cell.
    const issues=await list.evaluate(root=>{
      const rows=root.querySelectorAll(":scope > table > tbody > tr,:scope > li,:scope > article");
      return [...rows].map(row=>{
        const walker=document.createTreeWalker(row,NodeFilter.SHOW_TEXT),ys=[];
        for(let n=walker.nextNode();n;n=walker.nextNode()){
          if(!n.textContent.trim()||n.parentElement.closest(".sr-only"))continue;
          const range=document.createRange();
          range.selectNodeContents(n);
          for(const box of range.getClientRects())if(box.width>1)ys.push(box.y+box.height/2);
        }
        return Math.round(Math.max(...ys)-Math.min(...ys));
      }).filter(spread=>spread>12);
    });
    assert.deepEqual(issues,[]);
  }
}
async function scrollRow(page,list,action){
  const left=()=>list.evaluate(el=>el.scrollLeft);
  await list.scrollIntoViewIfNeeded();
  await list.focus();
  await page.keyboard.press("ArrowRight");
  await expect.poll(left).toBeGreaterThan(0);
  const cd=await page.context().newCDPSession(page);
  const {x,y,width,height}=await list.boundingBox();
  const send=(type,pos)=>cd.send("Input.dispatchTouchEvent",{type,touchPoints:pos?[{x:x+width*pos,y:y+height/2}]:[]});
  const initial=await left();
  await send("touchStart",.85);
  for(const p of [.7,.5,.3,.15])await send("touchMove",p);
  await send("touchEnd");
  await expect.poll(left).toBeGreaterThan(initial);
  await cd.detach();
  await action.focus();
  await expect.poll(()=>action.evaluate(el=>{
    const p=el.closest(".row-scroll,.record-list").getBoundingClientRect();
    const b=el.getBoundingClientRect();
    return b.left>=p.left-1&&b.right<=p.right+1;
  })).toBe(true);
  assert(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth+1));
}
module.exports={singleRows,scrollRow};
