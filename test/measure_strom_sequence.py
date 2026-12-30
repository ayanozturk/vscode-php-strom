"""Synthetic actual stdio server workload, intentionally temporary for PR comparison."""
import hashlib
import json
import os
import glob
import queue
import re
import subprocess
import sys
import threading
import time

def digest(value):
    return hashlib.sha256(json.dumps(value, sort_keys=True, separators=(",", ":"), ensure_ascii=False).encode()).hexdigest()

def source_references():
    prefix = "<?php\nnamespace Sample;\nclass Target {}\n"
    return prefix + "".join(f"function f{i}() {{ /* {'x'*360} */ return new Target(); }}\n" for i in range(300))

def source_clean():
    return "<?php\n" + "// An ordinary source note.\n"*5000 + "".join(f"function clean{i}(): int {{ return 1; }}\n" for i in range(160))

def source_dense():
    return "<?php\n" + "".join(f"function dense{i}(int $value): void {{ /* {'x'*96} */ $value->missing(); }}\n" for i in range(600))

def source_suppressed():
    return "<?php\n" + "// An ordinary source note.\n"*5000 + "".join(
        f"function mixed{i}(): int {{ return 'bad'; }}" + (" // @phpstan-ignore-line" if i%2==0 else "") + "\n"
        for i in range(160))

class Wire:
    def __init__(self, binary):
        self.profile = os.environ.get("STROM_GC_PROFILE") == "1"
        self.origin = time.monotonic_ns()
        command = ["taskset","-c",os.environ["STROM_SERVER_CPUS"],binary]
        self.p = subprocess.Popen(command, stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                                  stderr=subprocess.PIPE if self.profile else subprocess.DEVNULL)
        self.gc = []
        self.stages = {}
        self.before = {}
        if self.profile:
            self.gc_reader = threading.Thread(target=self.read_gc, daemon=True)
            self.gc_reader.start()
        self.frames = queue.Queue()
        self.seq = 0
        threading.Thread(target=self.read, daemon=True).start()

    def read_gc(self):
        for raw in self.p.stderr:
            line = raw.decode("utf-8",errors="replace").strip()
            if re.match(r"gc \d+ @", line):
                self.gc.append({"at":time.monotonic_ns()-self.origin, "trace":line})

    def sched(self, pid):
        result={}
        for path in glob.glob(f"/proc/{pid}/task/*/schedstat"):
            try:
                with open(path) as f:
                    vals=[int(x) for x in f.read().split()]
                result[path.split("/")[-2]]=vals[:3]
            except FileNotFoundError:
                pass
        return result

    def snapshot(self):
        if not self.profile:
            return
        self.before={"server":self.sched(self.p.pid),"client":self.sched(os.getpid())}

    def record(self, label, start, end, extra=None):
        if not self.profile:
            return
        rss = {}
        try:
            with open(f"/proc/{self.p.pid}/status") as proc:
                for line in proc:
                    if line.startswith(("VmRSS:", "VmHWM:", "Threads:", "voluntary_ctxt_switches:", "nonvoluntary_ctxt_switches:")):
                        key, value = line.split(":",1)
                        rss[key] = int(value.split()[0])
        except FileNotFoundError:
            pass
        after={"server":self.sched(self.p.pid),"client":self.sched(os.getpid())}
        deltas={}
        for role, vals in after.items():
            base=self.before.get(role,{})
            deltas[role]={tid:[v[i]-base.get(tid,[0,0,0])[i] for i in range(3)] for tid,v in vals.items()}
        self.stages[label] = {"schedstat_delta":deltas,"start":start-self.origin,"end":end-self.origin,**rss,**(extra or {})}

    def read(self):
        try:
            stream = self.p.stdout
            while True:
                header = stream.readline()
                if not header:
                    self.frames.put((None, time.monotonic_ns()))
                    return
                if not header.startswith(b"Content-Length:"):
                    raise RuntimeError("unexpected framing header")
                n = int(header.split(b":", 1)[1])
                if stream.readline() != b"\r\n":
                    raise RuntimeError("unexpected framing delimiter")
                raw = stream.read(n)
                if len(raw) != n:
                    raise RuntimeError("truncated frame")
                self.frames.put((json.loads(raw), time.monotonic_ns()))
        except Exception as e:
            self.frames.put((e, time.monotonic_ns()))

    def send(self, method, params, request=False):
        value={"jsonrpc":"2.0","method":method,"params":params}
        if request:
            self.seq += 1
            value["id"] = self.seq
        payload=json.dumps(value,ensure_ascii=False,separators=(",",":")).encode()
        self.p.stdin.write(f"Content-Length: {len(payload)}\r\n\r\n".encode()+payload)
        self.p.stdin.flush()
        return value.get("id")

    def next(self):
        value, now = self.frames.get(timeout=30)
        if value is None:
            raise RuntimeError("unexpected server EOF")
        if isinstance(value,Exception):
            raise value
        if "error" in value:
            raise RuntimeError("RPC error: " + str(value["error"]))
        return value,now

    def opened(self, uri, source):
        self.send("textDocument/didOpen", {"textDocument":{"uri":uri,"languageId":"php","version":1,"text":source}})

    def request(self, method, params, label=None):
        self.snapshot()
        start=time.monotonic_ns()
        ident=self.send(method,params,True)
        value, now=self.next()
        assert value.get("id")==ident and "result" in value, value
        self.record(label or method, start, now)
        return value["result"],now-start

    def save(self, uri, foreground=None, config=False, label=None):
        self.snapshot()
        start=time.monotonic_ns()
        if config:
            self.send("workspace/didChangeConfiguration", {"settings":{"completion":{"maxItems":2},"format":{"tabSize":2}}})
        self.send("textDocument/didSave", {"textDocument":{"uri":uri}})
        request_id=self.send("textDocument/documentSymbol",{"textDocument":{"uri":foreground}},True) if foreground else None
        diag=None
        ack=None
        publication=None
        response=None
        response_time=None
        while diag is None or ack is None or (foreground and response_time is None):
            value, now=self.next()
            if value.get("method")=="textDocument/publishDiagnostics":
                params=value["params"]
                assert params["uri"]==uri and diag is None, value
                diag=params["diagnostics"]
                publication=now-start
                assert isinstance(diag,list),value
            elif value.get("method")=="phpstrom/saveAnalysisFinished":
                params=value["params"]
                assert params["uri"]==uri and params["published"] is True and ack is None, value
                ack=now-start
            elif foreground and value.get("id")==request_id and response_time is None:
                response=value["result"]
                response_time=now-start
            else:
                raise RuntimeError("unexpected frame " + str(value))
        self.record(label or uri, start, start+max(ack, publication, response_time or 0),
                    {"publication_ns":publication,"ack_ns":ack,"foreground_ns":response_time})
        return diag,ack,response,response_time

    def close(self):
        self.p.stdin.close()
        rc=self.p.wait(timeout=30)
        assert rc==0,rc
        if self.profile:
            self.gc_reader.join(timeout=5)
            assert not self.gc_reader.is_alive()
        remaining, _=self.frames.get(timeout=10)
        assert remaining is None, remaining

    def abort(self):
        if self.p.poll() is None:
            self.p.kill()
            self.p.wait(timeout=10)

def run(binary, order):
    w=Wire(binary)
    try:
        refs="file:///combined/Refs.php"
        clean="file:///combined/Clean.php"
        dense="file:///combined/Dense.php"
        mixed="file:///combined/Suppressed.php"
        tiny="file:///combined/Tiny.php"
        sources={refs:source_references(),clean:source_clean(),dense:source_dense(),mixed:source_suppressed(),tiny:"<?php\nclass Tiny {}\n"}
        for uri, source in sources.items():
            w.opened(uri,source)
        ref_args={"textDocument":{"uri":refs},"position":{"line":2,"character":7},"context":{"includeDeclaration":True}}
        rename_args={"textDocument":{"uri":refs},"position":{"line":2,"character":7},"newName":"Replacement"}
        warm_refs,_=w.request("textDocument/references",ref_args, label="warm_references")
        assert len(warm_refs)==301,len(warm_refs)
        warm_rename,_=w.request("textDocument/rename",rename_args, label="warm_rename")
        assert len(warm_rename["changes"][refs])==301
        tiny_diagnostics,_,_,_=w.save(tiny, label="warm_tiny_save")
        assert tiny_diagnostics==[]
        warm_tiny,_=w.request("textDocument/documentSymbol",{"textDocument":{"uri":tiny}}, label="warm_tiny_symbol")
        assert warm_tiny
        diagnostics={}
        for uri, count in [(clean,0),(dense,600),(mixed,80)]:
            diagnostics[uri], _, _, _=w.save(uri,label="warm_"+uri.rsplit("/",1)[1])
            assert len(diagnostics[uri])==count,(uri,len(diagnostics[uri]),count)
        metrics={}
        hashes={}
        start=time.monotonic_ns()
        result,metrics["references"]=w.request("textDocument/references",ref_args,label="references")
        assert result==warm_refs
        hashes["references"]=digest(result)
        result,metrics["rename"]=w.request("textDocument/rename",rename_args,label="rename")
        assert result==warm_rename
        hashes["rename"]=digest(result)
        save_uris={"clean_save":clean,"dense_save":dense,"suppressed_save":mixed}
        for label in order:
            uri=save_uris[label]
            result,metrics[label],_,_=w.save(uri,label=label)
            assert result==diagnostics[uri]
            hashes[label]=digest(result)
        result,metrics["editor_config_save"],_,_=w.save(dense,config=True,label="editor_config_save")
        assert result==diagnostics[dense]
        hashes["editor_config_save"]=digest(result)
        w.send("textDocument/didChange",{"textDocument":{"uri":dense,"version":2},"contentChanges":[{"text":sources[dense]+"// changed diagnostic buffer\n"}]})
        result,metrics["changed_save_ack"],foreground,metrics["foreground_during_save"]=w.save(dense,foreground=tiny,label="changed_save_ack")
        assert result==diagnostics[dense] and foreground==warm_tiny
        hashes["changed_save_ack"]=digest(result)
        hashes["foreground_during_save"]=digest(foreground)
        metrics["total_workload"]=time.monotonic_ns()-start
        w.close()
        return dict(metrics=metrics,hashes=hashes,fixture_bytes={uri:len(s.encode()) for uri,s in sources.items()},stages=w.stages,gc=w.gc)
    finally:
        w.abort()

if __name__ == "__main__":
    order=sys.argv[2].split(",")
    assert set(order)=={"clean_save","dense_save","suppressed_save"} and len(order)==3
    print(json.dumps(run(sys.argv[1],order),sort_keys=True))
