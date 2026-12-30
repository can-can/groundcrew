// The two jobs calculate the rows independently. Only the job without write
// access starts the programs. The publisher compares hashes, never executes them.
import { createHash } from "node:crypto";
import { execFileSync } from "node:child_process";
import { readFileSync, writeFileSync, mkdtempSync, rmSync, appendFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { pathToFileURL } from "node:url";
import assert from "node:assert/strict";

const catalog = "https://github.com/can-can/groundcrew/releases/download/programs/programs.txt";
const registry = "https://registry.npmjs.org/";
const run = (cmd,args,opts={}) => execFileSync(cmd,args,{encoding:"utf8",...opts});
const hash = (value,alg="sha256") => createHash(alg).update(value).digest("hex");
const date = ms => new Date(ms).toISOString().slice(0,10);
const curl = url => run("curl",["-fsSL","--retry","3","--max-time","90",url]).trim();
const json = url => JSON.parse(curl(url));
export function manifestVersion(s) {
  assert.match(s,/^\d+\.\d+\.\d+(-\d+)?$/);
  return s;
}
const compare = (a,b) => a.localeCompare(b,"en",{numeric:true});
export function select(version,previous,today,fixed) {
  if (fixed && compare(version,fixed)>=0) return {version};
  if (previous && compare(previous.version,version)<=0)
    return previous.wait<=today ? {version:previous.version} : previous;
  return {version,wait:date(Date.parse(today)+3*86400000)};
}

// The installer already knows the architecture. It expects four fields.
export function installerPin(line, arch) {
  const [kind, name, cpu, version, bytes, digest, ...extra] = line.split(" ");
  assert.equal(kind, "program");
  assert.equal(cpu, arch);
  assert.equal(extra.length, 0);
  assert.match(name, /^(claude|codex|agy|grok)$/);
  assert.match(bytes, /^[1-9][0-9]{0,9}$/);
  assert.match(digest, /^([a-f0-9]{64}|[a-f0-9]{128})$/);
  return [name, manifestVersion(version), bytes, digest].join(" ");
}

function verifyClaude(file,v,cpu,dir) {
  const root="https://downloads.claude.ai/claude-code-releases/"+v+"/";
  for (const name of ["manifest.json","manifest.json.sig"]) run("curl",["-fsSL",root+name,"-o",join(dir,name)]);
  const key=curl("https://downloads.claude.ai/keys/claude-code.asc");
  run("gpg",["--homedir",dir,"--batch","--import"],{input:key});
  const status=run("gpg",["--homedir",dir,"--batch","--status-fd","1","--verify",join(dir,"manifest.json.sig"),join(dir,"manifest.json")]);
  assert.match(status,/^\[GNUPG:\] VALIDSIG .*31DDDE24DDFAB679F42D7BD2BAA929FF1A7ECACE(?: |$)/m);
  const manifest=JSON.parse(readFileSync(join(dir,"manifest.json")));
  const digest=run("tar",["-xzOf",file,"package/claude"],{encoding:null,maxBuffer:512*1024*1024});
  assert.equal(hash(digest),manifest.platforms["linux-"+cpu].checksum);
}

function verifyCodex(version,dist,dir){
  assert.equal(dist.attestations?.provenance?.predicateType,"https://slsa.dev/provenance/v1");
  // npm checks the registry signature and the signed provenance for the exact lock entry.
  writeFileSync(join(dir,"package.json"),JSON.stringify({name:"check-pin",version:"1.0.0",private:true}));
  run("npm",["install","--force","--ignore-scripts","--no-audit","--no-fund","@openai/codex@"+version],{cwd:dir});
  const lock=JSON.parse(readFileSync(join(dir,"package-lock.json")));
  assert.equal(lock.packages["node_modules/@openai/codex"].integrity,dist.integrity);
  const report=run("npm",["audit","signatures","--json"],{cwd:dir});
  const {invalid, missing} = JSON.parse(report);
  assert.equal(invalid.length,0);
  assert.equal(missing.length,0);
}

function discover(p,arch) {
  if(p==="agy"){
    const data=json("https://antigravity-cli-auto-updater-974169037036.us-central1.run.app/manifests/linux_"+arch+".json");
    const version=manifestVersion(data.url.split("/antigravity-cli/")[1].split("/")[0]);
    const sha=JSON.stringify(data).match(/[0-9a-f]{128}/i)?.[0];
    assert.ok(sha,"No Antigravity SHA-512");
    return {version,sha:sha.toLowerCase()};
  }
  if(p==="grok")return {version:manifestVersion(curl("https://x.ai/cli/stable"))};
  const pkg=p==="codex"?"@openai/codex":"@anthropic-ai/claude-code";
  const version=manifestVersion(json(registry+pkg+"/latest").version);
  const advisories=json("https://api.github.com/advisories?ecosystem=npm&affects="+encodeURIComponent(pkg));
  const fixed=advisories.flatMap(x=>x.vulnerabilities)
    .filter(x=>x.package.name===pkg).map(x=>x.first_patched_version?.identifier??x.first_patched_version)
    .filter(v=>typeof v==="string"&&/^\d+\.\d+\.\d+$/.test(v)&&compare(version,v)>=0).sort(compare).at(-1);
  const repo=p==="codex"?"openai/codex":"anthropics/claude-code";
  const tag=p==="codex"?"rust-v"+version:"v"+version;
  let note="";
  try {note=json("https://api.github.com/repos/"+repo+"/releases/tags/"+tag).body.split("\n")
    .map(s=>s.replace(/^[#* -]+/,"").trim()).find(s=>s.length>20)?.slice(0,150)??""}catch{}
  return {version,fixed,note};
}

function row(p,arch,v,address,sha,dir) {
  const cpu=arch==="amd64"?"x64":"arm64";
  const source=address.replace("VERSION",manifestVersion(v));
  const file=join(dir,"download");
  run("curl",["-fsSL","--max-time","600","--retry","3",source,"-o",file]);
  const bytes=readFileSync(file);
  const digest=hash(bytes,p==="grok"?"sha256":"sha512");
  if(p==="agy")assert.equal(digest,sha);
  if(p==="claude"||p==="codex"){
    const version=p==="codex"?v+"-linux-"+cpu:v;
    const pkg=p==="codex"?"@openai/codex":"@anthropic-ai/claude-code-linux-"+cpu;
    const dist=json(registry+pkg+"/"+version).dist;
    assert.equal(dist.tarball,source);
    assert.equal(dist.integrity,"sha512-"+Buffer.from(digest,"hex").toString("base64"));
    if(p==="claude")verifyClaude(file,v,cpu,dir);
    else verifyCodex(version,dist,dir);
  }
  return ["program",p,arch,v,bytes.length,digest].join(" ");
}

async function main(){
  const test=process.argv[2]==="test";
  const day=process.env.DAY||date(Date.now());
  const prev=await fetch(catalog);
  if(!prev.ok&&prev.status!==404)throw Error("Cannot read the published list");
  const old=prev.ok?(await prev.text()).split("\n"):[];
  const lines=["groundcrew-programs 1"];
  const table=readFileSync("scripts/programs.txt","utf8").split("\n").filter(s=>s&&!s.startsWith("#"));
  for(const arch of test?[process.argv[3]]:["amd64","arm64"]){
    const pins=[];
    for(const entry of table){
      const [p,a,base,size,sum,,address]=entry.split(/\s+/);
      if(a!==arch)continue;
      const was=old.find(l=>l.startsWith("program "+p+" "+arch+" "))||["program",p,arch,base,size,sum].join(" ");
      const current=was.split(" ")[3];
      const pending=old.find(l=>l.startsWith("pending "+p+" "+arch+" "))?.split(" ");
      const data=discover(p,arch);
      const fixed=data.fixed&&compare(data.fixed,current)>0?data.fixed:undefined;
      const next=select(data.version,pending&&{version:pending[3],wait:pending[4]},day,fixed);
      let selected=was;
      if(compare(next.version,current)>0){
        if(next.wait){
          lines.push(["pending",p,arch,next.version,next.wait,(next.version===data.version?data.sha:pending?.[5])||"-"].join(" "));
        }else{
          const dir=mkdtempSync(join(tmpdir(),"verify-"));
          try{
            selected=row(p,arch,next.version,address,next.version===data.version?data.sha:pending?.[5],dir);
          }finally{rmSync(dir,{recursive:true,force:true})}
        }
      }
      const v=selected.split(" ")[3];
      pins.push(installerPin(selected, arch));
      lines.push(selected);
      if(selected===was){
        const note=old.find(l=>l.startsWith("note "+p+" "+arch+" "+v+" "));
        if(note)lines.push(note);
      }else{
        const note=(v===data.version&&data.note)||"New official release. Startup checked on Linux.";
        lines.push(["note",p,arch,v,data.fixed||"-",note.replace(/[\r\n\x00-\x1f]/g," ")].join(" "));
      }
    }
    assert.equal(pins.length,4);
    const body=pins.join("\n")+"\n";
    if(test){
      writeFileSync("pins",body);
      appendFileSync(process.env.GITHUB_OUTPUT,arch+"="+hash(body)+"\n");
    }else assert.equal(hash(body),process.env[arch.toUpperCase()],"The downloads changed after the test");
  }
  if(!test)writeFileSync("programs.txt",lines.join("\n")+"\n");
}
if(process.argv[1]&&import.meta.url===pathToFileURL(process.argv[1]).href)await main();
