"""A real database-backed app for testing workspace routing and isolation."""
import json
import os
import subprocess
from http.server import BaseHTTPRequestHandler, HTTPServer


def query(sql):
    return subprocess.check_output(
        ["psql", os.environ["DATABASE_URL"], "-XAt", "-v", "ON_ERROR_STOP=1", "-c", sql],
        text=True,
    ).strip()


query("CREATE TABLE IF NOT EXISTS visits (id integer PRIMARY KEY, count integer NOT NULL)")
query("INSERT INTO visits VALUES (1, 0) ON CONFLICT DO NOTHING")


class App(BaseHTTPRequestHandler):
    def do_GET(self):
        count = query("SELECT count FROM visits WHERE id=1")
        body = json.dumps({"workspace": os.environ["EGDIR_WORKSPACE"], "visits": int(count)}).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_POST(self):
        query("UPDATE visits SET count=count+1 WHERE id=1")
        self.do_GET()


HTTPServer(("0.0.0.0", int(os.environ.get("PORT", "4000"))), App).serve_forever()
