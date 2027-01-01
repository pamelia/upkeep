#!/usr/bin/env node
// Renovate invokes "hashin name==version -r file" for a changed hashed pin.
// Refresh only that exact declaration. Never download or execute the package.
const fs = require('node:fs');
const {resolve,relative} = require('node:path');
const normalize = name => name.toLowerCase().replace(/[-_.]+/g,'-');
function refresh(text, pin, release) {
  const match = /^([a-z0-9][a-z0-9_.-]*)==([0-9][a-z0-9_.+!-]*)$/i.exec(pin);
  if (!match || normalize(release.info.name)!==normalize(match[1]) || release.info.version!==match[2])
    throw Error('PyPI release mismatch');
  const hashes = [...new Set(release.urls.filter(u=>!u.yanked).map(u=>u.digests.sha256))].sort();
  if (!hashes.length || !hashes.every(h=>/^[a-f0-9]{64}$/.test(h))) throw Error('invalid release hashes');
  let matches=0;
  const output=text.replace(/^([^\s=]+==[^\s]+)(?:(?:[ \t]|\\\r?\n)+--hash=sha256:[a-f0-9]{64})+[ \t]*(?=\r?$)/gm,
    (line,name)=>{
      if(name!==pin) return line;
      matches++;
      return [pin,...hashes.map(h=>'--hash=sha256:'+h)].join(' '+String.fromCharCode(92)+'\n    ');
    });
  if (matches!==1) throw Error('unsupported hashed requirement');
  return output;
}
async function main([pin,flag,path,...rest]) {
  if (rest.length || flag!=='-r' || !/^[a-z0-9][a-z0-9_.-]*==[0-9][a-z0-9_.+!-]*$/i.test(pin)) throw Error('unsupported hash request');
  const file=fs.realpathSync(path);
  if (resolve(path)!==file || relative(process.cwd(),file).startsWith('..')) throw Error('unsafe path');
  const url='https://pypi.org/pypi/'+pin.split('==').map(encodeURIComponent).join('/')+'/json';
  const res=await fetch(url,{redirect:'error',signal:AbortSignal.timeout(20000)});
  if (!res.ok) throw Error('release lookup failed');
  fs.writeFileSync(file,refresh(fs.readFileSync(file,'utf8'),pin,await res.json()));
}
if (require.main===module) main(process.argv.slice(2)).catch(()=>{console.error('Could not verify PyPI hashes');process.exitCode=1;});
module.exports={refresh,normalize};
