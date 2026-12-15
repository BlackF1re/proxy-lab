const { chromium } = require("playwright");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const net = require("node:net");
const path = require("node:path");
const os = require("node:os");
const { spawn } = require("node:child_process");
const dir = fs.mkdtempSync(path.join(os.tmpdir(), "blackfire-ui-"));
const key = "local-smoke-test-key";
const port = 18793;
const base = "http://127.0.0.1:" + port;
const exe = path.resolve(process.argv[2]);
fs.writeFileSync(path.join(dir,"config.yaml"),[
  'listen-port: "127.0.0.1:'+port+'"','enable-web-ui: true','api-key: "'+key+'"',
  'check-interval: 10080','cron-expression: "0 0 1 1 *"','concurrent: 4','sub-urls-concurrent: 2',
  'media-concurrent: 2','speed-concurrent: 1','timeout: 10000','save-method: local',
  'alive-test-url: "https://cp.cloudflare.com/generate_204"','output-dir: "./output"',
  'speed-test-url: ""','sub-urls: []','sub-urls-remote: []','dns:','  enable: false'
].join("\n")+"\n");
let holdProxy = true;
const sockets = new Set();
const falseProxy = net.createServer(socket => {
  sockets.add(socket);
  socket.on("close", () => sockets.delete(socket));
  socket.on("error", () => {});
  socket.once("data", () => {
    if (holdProxy) return;
    socket.write("HTTP/1.1 200 Connection established\r\n\r\n");
    socket.once("data", () => socket.end("HTTP/1.1 200 OK\r\nContent-Length: 6\r\n\r\nportal"));
  });
});
const env={...process.env,PROXY_LAB_ENGINE:"round",SUB_CHECK_AUDIT_DIR:path.join(dir,"reports"),SUB_CHECK_LOCAL_INPUT:path.join(dir,"input.yaml"),SUB_CHECK_CONTROL_FILE:path.join(dir,"lab-control.json"),SUB_CHECK_TRUST_PRIVATE_NETWORK:"1"};
delete env.SUB_CHECK_QUALITY_FILE; delete env.SUB_CHECK_HISTORY_DIR;
let log="";
function launch(){
 const process=spawn(exe,["-f",path.join(dir,"config.yaml")],{cwd:dir,env,stdio:["ignore","pipe","pipe"]});
 for(const s of [process.stdout,process.stderr])s.on("data",d=>log=(log+d).slice(-20000));
 return process;
}
let child=launch();
const delay=ms=>new Promise(r=>setTimeout(r,ms));
async function waitFor(fn,ms=20000){const end=Date.now()+ms;while(Date.now()<end){try{if(await fn())return}catch{}if(child.exitCode!==null)throw Error("checker exited "+child.exitCode+"\n"+log);await delay(200)}throw Error("condition timed out\n"+log)}
async function api(route){const r=await fetch(base+"/api/"+route,{headers:{"X-API-Key":key}});assert.equal(r.status,200);return r.json()}
(async()=>{
 let browser;
 try{
  await new Promise((resolve, reject) => falseProxy.once("error", reject).listen(0, "127.0.0.1", resolve));
  fs.writeFileSync(path.join(dir,"input.yaml"), [
    "proxies:",
    "  - {name: invalid-ss1, type: ss, server: example.com, port: 443, cipher: invalid-cipher, password: test}",
    "  - {name: invalid-ss2, type: ss, server: example.net, port: 443, cipher: invalid-cipher, password: test}",
    "  - {name: excluded, type: vless, server: excluded.example, port: 443}",
    "  - {name: unsupported, type: no-such-protocol, server: unknown.example, port: 443}",
    "  - {name: direct, type: direct, server: direct.example, port: 443}",
    `  - {name: false-connect, type: http, server: 127.0.0.1, port: ${falseProxy.address().port}}`,
    ""
  ].join("\n"));
  await waitFor(async()=>(await fetch(base+"/admin")).ok);
  await waitFor(()=>log.includes(base+"/admin"));
  assert.ok(!log.includes(key),"API key leaked to redirected console output");
  browser=await chromium.launch({channel:"msedge",headless:true});
  const context=await browser.newContext({viewport:{width:1440,height:960}});
  let page=await context.newPage();
  const errors=[];context.on("page",p=>p.on("pageerror",e=>errors.push(String(e))));
  page.on("pageerror",e=>errors.push(String(e)));
  await page.goto(base+"/admin");

  assert.match(page.url(),/\/admin\/lab(?:#dash)?$/);
  // Loopback browser signs in without a key.
  await page.locator("#workspace").waitFor({state:"visible"});
  await page.locator('#headerState[data-state="armed"]').waitFor();
  await page.reload();await page.locator("#workspace").waitFor({state:"visible"});
  assert.equal(await page.locator("html").getAttribute("lang"),"en");
  assert.equal(await page.locator("#themeTrigger").textContent(),"");
  assert.equal(await page.locator("#languageTrigger").textContent(),"");
  assert.equal(await page.locator("#languageTrigger use").getAttribute("href"),"/admin/flags.svg#fi-gb");
  await page.locator("#themeTrigger").click();
  assert.equal(await page.locator("#themeGrid .theme-choice").count(),16);
  assert.equal(await page.locator("#nightGrid .theme-choice").count(),6);
  await page.locator('[data-theme="black-gold"]').click();
  assert.equal(await page.evaluate(()=>getComputedStyle(document.body).backgroundColor),"rgb(0, 0, 0)");
  await page.locator("#themeClose").click();
  await page.locator('[data-tab="sources"]').click();
  await page.reload();await page.locator("#workspace").waitFor({state:"visible"});
  assert.equal(await page.locator("#sources").isVisible(),true);
  assert.equal(await page.evaluate(()=>getComputedStyle(document.body).backgroundColor),"rgb(0, 0, 0)");
  await page.locator("#languageTrigger").click();
  await page.locator('[data-language="ru"]').click();
  await page.locator('html[lang="ru"] #workspace').waitFor({state:"visible"});
  assert.equal(await page.locator("#sources").isVisible(),true);
  assert.equal(await page.locator("#languageTrigger use").getAttribute("href"),"/admin/flags.svg#fi-ru");
  assert.equal(await page.evaluate(()=>getComputedStyle(document.body).backgroundColor),"rgb(0, 0, 0)");
  await page.goto(base+"/admin");await page.locator('html[lang="ru"] #workspace').waitFor({state:"visible"});
  await page.locator("#languageTrigger").click();await page.locator('[data-language="en"]').click();
  await page.locator('html[lang="en"] #workspace').waitFor({state:"visible"});
  assert.equal(await page.locator("#sources").isVisible(),true);
  await page.locator('[data-tab="dash"]').click();
  const toggle=page.locator(".overview-top>.panel .panel-toggle").first();await toggle.click();assert.equal(await toggle.getAttribute("aria-expanded"),"false");await toggle.click();
  await page.locator("#headerState").hover();
  await page.locator("#runtimeTip").waitFor({state:"visible"});
  await page.locator('[data-tab="sources"]').click();
  const flags=await fetch(base+"/admin/flags.svg");assert.equal(flags.status,200);assert.ok((await flags.text()).includes('id="fi-de"'));
  const country=await page.evaluate(()=>countryElement("DE").textContent);assert.equal(country,"Germany");
  await page.locator("#bulk").fill("https://example.com/test\nhttps://example.net/test");
  await page.locator("#addSources").click();
  const catalog=await api("lab/catalog");assert.ok(catalog.text.includes("https://raw.githubusercontent.com/"));
  await page.locator("#sourceDraft").fill("https://example.org/test");
  await page.locator("#addSourceRow").click();
  const rowHeights=await page.locator("#sourceRows button").evaluateAll(bs=>bs.map(b=>Math.round(b.getBoundingClientRect().height)));
  assert.ok(rowHeights.every(h=>h===40),JSON.stringify(rowHeights));
  assert.equal(await page.locator("#sourceDraft").inputValue(),"");
  await page.locator("#sourceDraft").fill("http://example.com:2054/sub/test");
  assert.equal(await page.locator("#addSourceRow").isDisabled(),true);
  await page.locator("#allowHTTPSource").check();
  await page.locator("#addSourceRow").click();
  assert.equal(await page.locator("#dirtyBadge").isVisible(),true);
  await page.locator("#save").click();
  await page.locator("#notice").waitFor({state:"visible"});
  await page.locator("#notice").waitFor({state:"hidden",timeout:8000});
  await waitFor(async()=>{const s=await api("lab/settings");return s.settings.sources?.length===4&&s.settings.allow_http_sources===true&&s.settings.sources.includes("http://example.com:2054/sub/test")});
  assert.equal(await page.locator("#dirtyBadge").isVisible(),false);
  await page.locator('[data-tab="rules"]').click();
  assert.equal(await page.locator("#continuous").isChecked(),false);
  // Explicit selection must persist and affect the actual run, not just
  // display checkboxes. The three selected fixtures exercise checkpoint
  // recovery; the excluded, unknown and direct fixtures never enter it.
  await page.locator("#protocolNone").click();
  assert.equal(await page.locator("#protocolChoices input:checked").count(),0);
  await page.locator('#protocolChoices input[value="ss"]').check();
  await page.locator('#protocolChoices input[value="http"]').check();
  await page.locator("#save").click();
  await waitFor(async()=>{const a=await api("lab/settings");return JSON.stringify(a.settings.protocols)===JSON.stringify(["ss","http"])});
  await page.locator("#notice").waitFor({state:"hidden",timeout:8000});
  await page.reload();await page.locator("#workspace").waitFor({state:"visible"});
  assert.equal(await page.locator("#protocolChoices input:checked").count(),2);
  assert.equal(await page.locator('#protocolChoices input[value="vless"]').isChecked(),false);
  assert.equal(await page.locator("#targets .editor-row.draft").count(),1);
  assert.equal(await page.locator("#qualityExpert").isVisible(),false);
  assert.equal(await page.locator("#quality-min_mbps").getAttribute("step"),"any");
  if(!await page.locator("#qualityEnabled").isChecked())await page.locator("#qualityEnabled").check();
  await page.locator("#quality-min_mbps").fill("15.5");
  assert.equal(await page.locator("#quality-min_mbps").inputValue(),"15.5");
  assert.equal(await page.locator("#dirtyBadge").isVisible(),true);
  await page.locator('[data-tab="dash"]').click();
  await page.locator("#start").click();
  assert.equal((await api("lab/stats")).checking,false);
  await page.locator("#reload").click();
  await page.locator('[data-tab="dash"]').click();
  await page.locator("#start").click();
  await waitFor(async()=>{
    const x=await api("lab/stats");
    return x.checking && x.live.alive_done===2 && fs.existsSync(path.join(dir,"reports","pending-run.json"));
  });
  const started=(await api("lab/stats")).live.started;
  await page.close();
  page=await context.newPage();
  await page.goto(base+"/admin");
  await page.locator('#headerState[data-state="processing"]').waitFor();
  assert.equal((await api("lab/stats")).live.started,started);
  const exit=new Promise(resolve=>child.once("exit",resolve));
  child.kill("SIGKILL");
  await exit;
  holdProxy=false;
  for(const socket of sockets)socket.destroy();
  child=launch();
  await waitFor(async()=>{const x=await api("lab/stats");return !x.checking&&x.runs.length>0},30000);
  const live=(await api("lab/stats")).live;
  assert.equal(live.started,started);
  assert.equal(live.source_total,1);assert.equal(live.source_done,1);assert.equal(live.queue_ready,1);assert.equal(live.outcome,1);
  assert.equal(live.scheduled,3);
  assert.equal(live.alive_done,3);assert.equal(live.alive_pass,0);assert.equal(live.exported,0);
  await page.locator("#stages .flow-step").first().waitFor();
  const run=(await api("lab/stats")).runs[0];
  await page.waitForFunction(() => /\d+:\d{2}:\d{2}/.test(document.querySelector("#rate").textContent) && !document.querySelector("#start").disabled);
  const largeReport = path.join(dir, "reports", run.id, "memberships.csv");
  assert.ok(!fs.existsSync(largeReport),"detailed memberships report must be opt-in");
  assert.ok(!fs.existsSync(path.join(dir,"reports",run.id,"nodes.csv")),"detailed nodes report must be opt-in");
  fs.writeFileSync(largeReport, "");
  fs.truncateSync(largeReport, 129 * 1024 * 1024);
  const zip=await fetch(base+"/api/lab/report?run="+encodeURIComponent(run.id),{headers:{"X-API-Key":key}});
  assert.equal(zip.status,200);assert.equal(Buffer.from(await zip.arrayBuffer()).subarray(0,2).toString(),"PK");
  await page.evaluate(() => Object.defineProperty(window, "showSaveFilePicker", {value: undefined, configurable: true}));
  const download = page.waitForEvent("download");
  await page.locator("#downloadReport").click();
  const archive = await download;
  assert.equal(archive.suggestedFilename(), run.id + ".zip");
  assert.equal(await archive.failure(), null);
  const unauthorized=await fetch(base+"/api/lab/report?run="+encodeURIComponent(run.id));assert.equal(unauthorized.status,401);
  const db=await api("lab/database");assert.equal(db.known,3);assert.equal(db.observations,3);
  await page.locator('[data-tab="nodes"]').click();
  assert.equal(await page.locator("#nodeFilter").inputValue(), "all");
  await page.locator("#nodeFilter").selectOption("quality");
  await page.locator("#nodeFilter").selectOption("all");
  await page.locator("#nodeLoad").click();
  await page.locator("#nodeRows").getByText("example.com",{exact:false}).waitFor();
  await page.locator("#nodeRows th").first().click();
  await page.locator('#nodeRows th[aria-sort="ascending"]').waitFor();
  // A transient SQL/API failure during the final refresh must not mark the
  // stale page as fresh or postpone the retry for the idle 60-second interval.
  await page.waitForFunction(() => !nodesPending);
  const nodeRoute = /\/api\/lab\/nodes\?/;
  let nodeRefreshRequests = 0;
  await page.route(nodeRoute, async route => {
    if (++nodeRefreshRequests === 1) {
      await route.fulfill({status:503,contentType:"application/json",body:JSON.stringify({error:"temporary database failure"})});
    } else {
      await route.continue();
    }
  });
  await page.evaluate(() => refreshVisibleNodes(true));
  await waitFor(() => nodeRefreshRequests >= 2, 25000);
  await page.waitForFunction(() => !nodesPending && nodeAppliedGeneration === nodeRefreshGeneration);
  await page.unroute(nodeRoute);
  const duration = await page.evaluate(() => {
    renderDuration({checking:false,live:{started:2000,finished:0},runs:[{status:{started:"2020-01-01T00:00:00Z",finished:"2020-01-01T00:01:05Z"}}]});
    const text = document.querySelector("#rate").textContent;
    renderDuration(stats);
    return text;
  });
  assert.match(duration,/00:01:05/);

  for(const lang of ["en","ru"]){
    await page.goto(base+"/admin/lab?lang="+lang+"#dash");
    await page.locator("#workspace").waitFor({state:"visible"});
    for(const width of [1440,1024,768,390,320]){
      await page.setViewportSize({width,height:844});
      const boxes=await Promise.all(["#themeTrigger","#languageTrigger","#headerState"].map(x=>page.locator(x).boundingBox()));
      assert.ok(boxes.every(x=>x&&x.x>=0&&x.x+x.width<=width+1),JSON.stringify({lang,width,boxes}));
      assert.ok(Math.abs(boxes[0].width-boxes[1].width)<=1);
      assert.ok(Math.abs(boxes[0].y-boxes[1].y)<=1);
      assert.ok(boxes[0].x+boxes[0].width<=boxes[1].x+1);
      for(const menu of ["theme","language"]){
        await page.locator("#"+menu+"Trigger").click();
        const rect=await page.locator("#"+menu+"Pop").boundingBox();
        assert.ok(rect&&rect.x>=0&&rect.x+rect.width<=width+1&&rect.y+rect.height<=845,JSON.stringify({lang,width,menu,rect}));
        await page.keyboard.press("Escape");
      }
      for(const tab of ["dash","sources","rules","subscriptions","nodes","history"]){
        await page.locator('[data-tab="'+tab+'"]').click();
        await page.locator("#"+tab).waitFor({state:"visible"});
        const dims=await page.evaluate(()=>({width:document.documentElement.clientWidth,scroll:document.documentElement.scrollWidth,y:window.scrollY}));
        assert.ok(dims.scroll<=dims.width+2,JSON.stringify({lang,width,tab,dims}));
        assert.ok(dims.y<=2,JSON.stringify({lang,width,tab,dims}));
      }
      await page.locator('[data-tab="dash"]').click();
    }
  }
  assert.equal(await page.locator("#metrics").isVisible(),true);
  assert.deepEqual(errors,[]);
  console.log("Browser smoke: login, source save, manual run, durable database, nodes, mobile viewport OK");
 }finally{if(browser)await browser.close();child.kill();for(const socket of sockets)socket.destroy();falseProxy.close();await delay(300);try{fs.rmSync(dir,{recursive:true,force:true})}catch{}}
})().catch(e=>{console.error(e);console.error(log);process.exitCode=1});
