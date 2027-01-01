"""Ephemeral OIDC token endpoint and echo backend for the kind test."""

import base64
from http.server import BaseHTTPRequestHandler, HTTPServer
import json
from pathlib import Path
import ssl
import subprocess
import threading
import time
from urllib.parse import parse_qs

ISSUER = "https://issuer.edge.svc.cluster.local/application/o/factory-edge/"
CLIENT_ID = "factory-edge"


def encode(data):
    return base64.urlsafe_b64encode(data).rstrip(b"=").decode()


def signed_token(subject):
    now = int(time.time())
    groups = {
        "operator": ["authentik Admins"],
        "factory-operator": ["factory-operators"],
        "applicant": ["applicants"],
        # A member of the homelab Discord server and nothing else.
        "member": ["discord-1501965852042330302"],
    }[subject]
    claims = {
        "iss": ISSUER,
        "aud": CLIENT_ID,
        "sub": subject,
        "iat": now,
        "exp": now + 600,
        "groups": groups,
        "edge_groups": ",".join(groups),
    }
    header = {"alg": "RS256", "kid": "test"}
    payload = ".".join(encode(json.dumps(part).encode()) for part in [header, claims])
    signature = subprocess.check_output(
        ["openssl", "dgst", "-sha256", "-sign", "/test/key.pem"], input=payload.encode()
    )
    return payload + "." + encode(signature)


class Fixture(BaseHTTPRequestHandler):
    def reply(self, obj, status=200):
        body = json.dumps(obj).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_GET(self):
        if self.path == "/application/o/factory-edge/jwks/":
            modulus = (
                subprocess.check_output(
                    ["openssl", "rsa", "-in", "/test/key.pem", "-modulus", "-noout"]
                )
                .decode()
                .strip()
                .split("=")[1]
            )
            self.reply(
                {
                    "keys": [
                        {
                            "kid": "test",
                            "kty": "RSA",
                            "alg": "RS256",
                            "e": "AQAB",
                            "n": encode(bytes.fromhex(modulus)),
                        }
                    ]
                }
            )
        else:
            out = {"authorization": self.headers.get("Authorization")}
            if "X-Hindsight-Groups" in self.headers:
                out["hindsight_groups"] = self.headers.get("X-Hindsight-Groups")
            if "X-Gallery-Groups" in self.headers:
                out["gallery_groups"] = self.headers.get("X-Gallery-Groups")
            self.reply(out)

    def do_POST(self):
        assert self.path == "/application/o/token/"
        data = parse_qs(self.rfile.read(int(self.headers["Content-Length"])).decode())
        secret = Path("/test/client-secret").read_text().strip()
        if "Authorization" in self.headers:
            pair = base64.b64encode(f"{CLIENT_ID}:{secret}".encode()).decode()
            valid = (
                self.headers["Authorization"] == f"Basic {pair}"
                and "client_secret" not in data
            )
        else:
            valid = (
                data.get("client_id") == [CLIENT_ID]
                and data.get("client_secret") == [secret]
            )
        if not valid:
            self.reply({"error": "invalid_client"}, status=401)
            return
        subject = data["code"][0]
        assert subject in ("operator", "factory-operator", "applicant", "member")
        self.reply(
            {
                "token_type": "Bearer",
                "expires_in": 600,
                "access_token": "fixture-access-" + subject,
                "id_token": signed_token(subject),
            }
        )


if __name__ == "__main__":
    server = HTTPServer(("", 8443), Fixture)
    tls = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    tls.load_cert_chain("/test/ca.pem", "/test/key.pem")
    server.socket = tls.wrap_socket(server.socket, server_side=True)
    threading.Thread(target=server.serve_forever, daemon=True).start()
    HTTPServer(("", 8080), Fixture).serve_forever()
