"""Synthetic actual stdio server workload, intentionally temporary for PR comparison."""
import hashlib
import json
import os
import queue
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
        self.p = subprocess.Popen([binary], stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL)
        self.frames = queue.Queue()
        self.seq = 0
        threading.Thread(target=self.read, daemon=True).start()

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

    def request(self, method, params):
        start=time.monotonic_ns()
        ident=self.send(method,params,True)
        value, now=self.next()
        assert value.get("id")==ident and "result" in value, value
        return value["result"],now-start

    def save(self, uri, foreground=None, config=False):
        start=time.monotonic_ns()
        if config:
            self.send("workspace/didChangeConfiguration", {"settings":{"completion":{"maxItems":2},"format":{"tabSize":2}}})
        self.send("textDocument/didSave", {"textDocument":{"uri":uri}})
        request_id=self.send("textDocument/documentSymbol",{"textDocument":{"uri":foreground}},True) if foreground else None
        diag=None
        ack=None
        response=None
        response_time=None
        while diag is None or ack is None or (foreground and response_time is None):
            value, now=self.next()
            if value.get("method")=="textDocument/publishDiagnostics":
                params=value["params"]
                assert params["uri"]==uri and diag is None, value
                diag=params["diagnostics"]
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
        return diag,ack,response,response_time

    def close(self):
        self.p.stdin.close()
        rc=self.p.wait(timeout=30)
        assert rc==0,rc
        remaining, _=self.frames.get(timeout=10)
        assert remaining is None, remaining

    def abort(self):
        if self.p.poll() is None:
            self.p.kill()
            self.p.wait(timeout=10)

def run(binary):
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
        warm_refs,_=w.request("textDocument/references",ref_args)
        assert len(warm_refs)==301,len(warm_refs)
        warm_rename,_=w.request("textDocument/rename",rename_args)
        assert len(warm_rename["changes"][refs])==301
        tiny_diagnostics,_,_,_=w.save(tiny)
        assert tiny_diagnostics==[]
        warm_tiny,_=w.request("textDocument/documentSymbol",{"textDocument":{"uri":tiny}})
        assert warm_tiny
        diagnostics={}
        for uri, count in [(clean,0),(dense,600),(mixed,80)]:
            diagnostics[uri], _, _, _=w.save(uri)
            assert len(diagnostics[uri])==count,(uri,len(diagnostics[uri]),count)
        metrics={}
        hashes={}
        start=time.monotonic_ns()
        result,metrics["references"]=w.request("textDocument/references",ref_args)
        assert result==warm_refs
        hashes["references"]=digest(result)
        result,metrics["rename"]=w.request("textDocument/rename",rename_args)
        assert result==warm_rename
        hashes["rename"]=digest(result)
        for label,uri in [("clean_save",clean),("dense_save",dense),("suppressed_save",mixed)]:
            result,metrics[label],_,_=w.save(uri)
            assert result==diagnostics[uri]
            hashes[label]=digest(result)
        result,metrics["editor_config_save"],_,_=w.save(dense,config=True)
        assert result==diagnostics[dense]
        hashes["editor_config_save"]=digest(result)
        w.send("textDocument/didChange",{"textDocument":{"uri":dense,"version":2},"contentChanges":[{"text":sources[dense]+"// changed diagnostic buffer\n"}]})
        result,metrics["changed_save_ack"],foreground,metrics["foreground_during_save"]=w.save(dense,foreground=tiny)
        assert result==diagnostics[dense] and foreground==warm_tiny
        hashes["changed_save_ack"]=digest(result)
        hashes["foreground_during_save"]=digest(foreground)
        metrics["total_workload"]=time.monotonic_ns()-start
        w.close()
        return dict(metrics=metrics,hashes=hashes,fixture_bytes={uri:len(s.encode()) for uri,s in sources.items()})
    finally:
        w.abort()

if __name__ == "__main__":
    print(json.dumps(run(sys.argv[1]),sort_keys=True))
