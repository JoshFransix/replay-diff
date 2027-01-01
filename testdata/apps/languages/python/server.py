import json
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.request import Request, urlopen


class Handler(BaseHTTPRequestHandler):
    def do_GET(self):
        status, body = 200, b"{}"
        if self.path == "/call":
            request = Request(
                "https://api.payments.test/v1/charges",
                data=json.dumps({"amount": 100}).encode(),
                headers={"Content-Type": "application/json"},
            )
            with urlopen(request) as response:
                status, body = response.status, response.read()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.end_headers()
        self.wfile.write(body)


ThreadingHTTPServer(("0.0.0.0", 8080), Handler).serve_forever()
