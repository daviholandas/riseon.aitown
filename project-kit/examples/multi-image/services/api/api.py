from http.server import BaseHTTPRequestHandler, HTTPServer


def response(path):
    if path == "/jobs/next":
        return 200, b"reindex\n"
    return 404, b"not found\n"


class Handler(BaseHTTPRequestHandler):
    def do_GET(self):
        status, body = response(self.path)
        self.send_response(status)
        self.send_header("Content-Type", "text/plain; charset=utf-8")
        self.end_headers()
        self.wfile.write(body)


if __name__ == "__main__":
    HTTPServer(("", 8080), Handler).serve_forever()
