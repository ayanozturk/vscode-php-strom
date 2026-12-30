"""Synthetic actual stdio server workload, intentionally temporary for PR comparison."""
import hashlib
import json
import os
import queue
import subprocess
import sys
import threading
import time
import tempfile
import re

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
        self.trace = tempfile.TemporaryFile() if os.environ.get("STROM_GC_PROFILE")=="1" else None
        self.p = subprocess.Popen([binary], stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=self.trace or subprocess.DEVNULL)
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

    def gc_offset(self):
        return os.fstat(self.trace.fileno()).st_size if self.trace else 0

    def gc_since(self, offset):
        if not self.trace:
            return {"gc_events":0}
        end=self.gc_offset()
        trace=os.pread(self.trace.fileno(),end-offset,offset).decode(errors="replace")
        # gctrace is an observation only; do not attribute a particular pause to
        # latency without additional evidence. Count completed trace lines.
        return {"gc_events":len(re.findall(r"(?m)^gc \d+ @",trace))}

    def memory(self):
        fields={}
        with open(f"/proc/{self.p.pid}/status") as proc:
            for line in proc:
                if line.startswith(("VmRSS:","VmHWM:")):
                    key,value,*_=line.split()
                    fields[key.rstrip(":")]=int(value)
        return fields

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


def run_isolated(binary,mode):
    w=Wire(binary)
    try:
        uri="file:///combined/Isolated.php"
        source=source_clean() if mode=="clean" else source_suppressed()
        expected=0 if mode=="clean" else 80
        w.opened(uri,source)
        metrics={}
        profiles={}
        expected_diag=None
        for label in ("cold_save","warm_save","second_warm_save"):
            offset=w.gc_offset()
            result,metrics[label],_,_=w.save(uri)
            assert len(result)==expected,(label,len(result),expected)
            if expected_diag is None:
                expected_diag=result
            else:
                assert result==expected_diag
            profiles[label]={**w.gc_since(offset),**w.memory()}
        w.close()
        return dict(metrics=metrics,profiles=profiles,sha=digest(expected_diag),findings=expected,bytes=len(source.encode()))
    finally:
        w.abort()
        if w.trace:
            w.trace.close()

if __name__=="__main__":
    print(json.dumps(run_isolated(sys.argv[1],sys.argv[2]),sort_keys=True))
