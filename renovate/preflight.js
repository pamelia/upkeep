// The queue reads immutable GitHub trees. The publisher reads the same Git
// objects locally. Hash inputs and proposed blobs, never store source or logs.
const fs = require('node:fs');
const {join, dirname, basename, relative} = require('node:path');
const {pathToFileURL} = require('node:url');
const {createHash} = require('node:crypto');
const {execFileSync} = require('node:child_process');

const digest = value => createHash('sha256').update(JSON.stringify(value)).digest('hex');
const oid = s => /^[a-f0-9]{40}$/.test(s);
function blob(data) {
  return createHash('sha1').update('blob '+Buffer.byteLength(data)+'\0').update(data).digest('hex');
}

function init(db) {
  db.exec(`CREATE TABLE IF NOT EXISTS failed_proposals(
    head TEXT PRIMARY KEY, inputs TEXT NOT NULL, proposal TEXT NOT NULL);
    CREATE INDEX IF NOT EXISTS proposal_lookup ON failed_proposals(inputs,proposal);
    CREATE TABLE IF NOT EXISTS untidy_modules(
    fingerprint TEXT PRIMARY KEY);`);
}

const goFile = p => ['go.mod','go.sum'].includes(basename(p));
const below = (dir,path) => dir==='.' || path.startsWith(dir+'/');
function relevant(paths, file) {
  return paths.some(p=>{
    if (p===file) return true;
    if (goFile(p)) return /(^|\/)go\.work(\.sum)?$/.test(file) ||
      (below(dirname(p),file) && (goFile(file)||file.endsWith('.go')));
    return dirname(file)===dirname(p) &&
      ['package.json','package-lock.json','Dockerfile','requirements.txt'].includes(basename(file));
  });
}
function inputs(tree, paths) {
  const files=tree.filter(f=>f.type==='blob' && relevant(paths,f.path));
  return signature(files);
}
function signature(files) {
  if (!files.every(f=>f.sha===null || oid(f.sha))) throw Error('missing proposal blobs');
  return digest(files.map(f=>[f.path,f.sha]).sort(([a],[b])=>a<b?-1:a>b?1:0));
}

// Only the signed, single-commit bot PR and its exact failed Actions gate
// qualify. A successful rerun on the same head clears the failure.
async function failed(db, request, prefix, commit, revision) {
  const paths=commit.files.map(f=>f.filename);
  async function fingerprint(ref) {
    const data=await request(prefix+'/git/trees/'+ref+'?recursive=1');
    if (data.truncated || !Array.isArray(data.tree)) throw Error('incomplete dependency tree');
    return inputs(data.tree,paths);
  }
  let row=db.prepare('SELECT inputs FROM failed_proposals WHERE head=?').get(commit.sha);
  const parent=commit.parents[0].sha;
  if (!row) {
    row={inputs:await fingerprint(parent)};
    const proposal=signature(commit.files.map(f=>({path:f.filename,sha:f.sha})));
    db.prepare('INSERT INTO failed_proposals VALUES(?,?,?)').run(commit.sha,row.inputs,proposal);
  }
  return parent===revision || row.inputs===await fingerprint(revision);
}

function checkout(root, revision, cacheDir) {
  if (!root || !oid(revision)) throw Error('invalid checkout');
  const git=(args,input)=>execFileSync('git',args,{cwd:root,input,timeout:15000,maxBuffer:24<<20,
    env:{PATH:process.env.PATH,GIT_CONFIG_NOSYSTEM:'1',GIT_CONFIG_GLOBAL:'/dev/null',GIT_NO_LAZY_FETCH:'1'},
    stdio:['pipe','pipe','ignore']});
  let tree;
  return {
    cacheDir,
    get tree() {
      if (!tree) tree=git(['ls-tree','-rz',revision]).toString().split('\0').filter(Boolean).map(line=>{
        const i=line.indexOf('\t');
        const [mode,type,sha]=line.slice(0,i).split(' ');
        return {mode,type,sha,path:line.slice(i+1)};
      });
      return tree;
    },
    // Read tracked blobs by object ID. Do not follow symlinks, open
    // untracked files or run checkout filters in the proposed repository.
    read(files) {
      if (!files.every(f=>oid(f.sha) && /^100(644|755)$/.test(f.mode))) throw Error('unsafe module file');
      const data=git(['cat-file','--batch'],files.map(f=>f.sha+'\n').join(''));
      let offset=0;
      return files.map(f=>{
        const end=data.indexOf(10,offset);
        const [id,type,size]=data.toString('ascii',offset,end).split(' ');
        if (end<0 || id!==f.sha || type!=='blob' || !/^\d+$/.test(size)) throw Error('invalid module blob');
        offset=end+1+Number(size)+1;
        if (offset>data.length) throw Error('short module blob');
        return data.subarray(end+1,offset-1);
      });
    },
  };
}

function tidy(source, dir, changes) {
  const tmp=fs.mkdtempSync('/tmp/upkeep-go-');
  try {
    const root=join(tmp,'module');
    const files=source.tree.filter(f=>below(dir,f.path) && (goFile(f.path)||f.path.endsWith('.go'))
      && !/(^|\/)vendor\//.test(f.path));
    if (files.length>5000 || !files.some(f=>f.path===join(dir,'go.mod'))) return 'retry';
    const contents=source.read(files);
    for (const [i,f] of files.entries()) {
      const path=join(root,relative(dir,f.path));
      if (!path.startsWith(root+'/')) return 'retry';
      fs.mkdirSync(dirname(path),{recursive:true});
      fs.writeFileSync(path,contents[i]);
    }
    for (const f of changes) fs.writeFileSync(join(root,basename(f.path)),f.contents);
    // Reuse only Renovate's download mirror. Go verifies the module
    // archives again in a fresh cache, with public proxy fallback on misses.
    const proxy='https://proxy.golang.org';
    const mirror=source.cacheDir && pathToFileURL(join(source.cacheDir,'pkg/mod/cache/download')).href;
    const go=(...args)=>execFileSync('/usr/local/go/bin/go',['mod',...args],{
      cwd:root,timeout:90000,maxBuffer:4<<20,stdio:['ignore','pipe','ignore'],
      env:{PATH:'/usr/local/go/bin:/usr/bin:/bin',HOME:tmp,GOPATH:join(tmp,'go'),GOWORK:'off',
        GOENV:'off',GOTOOLCHAIN:'local',GOVCS:'*:off',GOPROXY:mirror?mirror+','+proxy:proxy,
        GOSUMDB:'sum.golang.org',GOFLAGS:'-modcacherw',CGO_ENABLED:'0'}});
    // A local replace could read outside the isolated module.
    const mod=JSON.parse(go('edit','-json'));
    if (mod.Replace?.some(r=>!r.New.Version)) return 'retry';
    try { go('tidy','-diff'); }
    catch (err) {
      if (err.status===1 && /^diff current\/go\.(mod|sum) tidy\/go\./m.test(String(err.stdout))) return 'waiting';
      return 'retry';
    }
    return 'ready';
  } catch { return 'retry'; }
  finally { fs.rmSync(tmp,{recursive:true,force:true}); }
}

function check(db,source,changes,notify) {
  if (!changes.length) return true;
  if (!changes.some(f=>goFile(f.path)) && !db.prepare('SELECT 1 FROM failed_proposals LIMIT 1').get()) return true;
  // Renovate can supply an initial go.mod and then its final artifact
  // at the same path. Compare the effective commit with GitHub's file list.
  const before=new Map(source.tree.map(f=>[f.path,f.sha]));
  const final=new Map(changes.map(f=>[f.path,f]));
  const proposed=[...final.values()].map(f=>({path:f.path,sha:f.type==='deletion'?null:blob(f.contents)}))
    .filter(f=>before.get(f.path)!==f.sha);
  if (!proposed.length) return false;
  const paths=proposed.map(f=>f.path);
  const dirs=new Set(paths.filter(goFile).map(dirname));
  if (proposed.some(f=>!f.sha && goFile(f.path))) return false;
  const base=inputs(source.tree,paths);
  if (db.prepare('SELECT 1 FROM failed_proposals WHERE inputs=? AND proposal=?').get(base,signature(proposed))) return false;
  for (const dir of dirs) {
    const inModule=f=>dirname(f.path)===dir && goFile(f.path);
    const edits=proposed.filter(inModule).map(f=>final.get(f.path));
    const key=digest([inputs(source.tree,edits.map(f=>f.path)),signature(proposed.filter(inModule))]);
    if (db.prepare('SELECT 1 FROM untidy_modules WHERE fingerprint=?').get(key)) return false;
    const result=tidy(source,dir,edits);
    if (result==='waiting') db.prepare('INSERT OR IGNORE INTO untidy_modules VALUES(?)').run(key);
    if (result!=='ready') {
      notify(join(dir,'go.mod'),result,key);
      return false;
    }
  }
  return true;
}

module.exports={init,failed,checkout,check,blob,inputs};
