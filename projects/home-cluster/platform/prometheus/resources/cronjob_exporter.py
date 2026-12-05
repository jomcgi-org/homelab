"""Expose CronJob controller completion events while Kubernetes retains them."""

import os
import json
import re
import ssl
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from urllib.parse import urlencode
from urllib.request import Request, urlopen

ACCOUNT = Path("/var/run/secrets/kubernetes.io/serviceaccount")
SELECTOR = "involvedObject.kind=CronJob,reason=SawCompletedJob"


def metrics(events):
    samples = set()
    for event in events:
        owner = event["involvedObject"]
        if event.get("source", {}).get("component") != "cronjob-controller":
            continue
        match = re.fullmatch(
            r"Saw completed job: ([a-z0-9.-]+), condition: (Complete|Failed)",
            event["message"],
        )
        if match:
            metric = (
                "cronjob_completed_job"
                if match[2] == "Complete"
                else "cronjob_failed_job"
            )
            samples.add(
                f'{metric}{{namespace="{owner["namespace"]}",'
                f'cronjob="{owner["name"]}",job_name="{match[1]}"}} 1\n'
            )
    return "".join(sorted(samples)).encode()


class Handler(BaseHTTPRequestHandler):
    def do_GET(self):
        if self.path != "/metrics":
            self.send_error(404)
            return
        try:
            query = urlencode({"fieldSelector": SELECTOR})
            request = Request(
                f"https://{os.environ['KUBERNETES_SERVICE_HOST']}/api/v1/events?{query}",
                headers={"Authorization": "Bearer " + (ACCOUNT / "token").read_text()},
            )
            with urlopen(request, context=self.server.context, timeout=5) as response:
                body = metrics(json.load(response)["items"])
        except (OSError, ValueError, KeyError):
            self.send_error(503)
            return
        self.send_response(200)
        self.send_header("Content-Type", "text/plain; version=0.0.4")
        self.end_headers()
        self.wfile.write(body)


if __name__ == "__main__":
    server = ThreadingHTTPServer(("", 8080), Handler)
    server.context = ssl.create_default_context(cafile=str(ACCOUNT / "ca.crt"))
    server.serve_forever()
