import json
import os
import ssl
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

counts = {}
lock = threading.Lock()


class Handler(BaseHTTPRequestHandler):
    def do_GET(self):
        self.handle_request()

    def do_POST(self):
        self.handle_request()

    def handle_request(self):
        length = int(self.headers.get('Content-Length', '0'))
        if length > 1048576:
            self.send_error(413)
            return
        try:
            request = json.loads(self.rfile.read(length) or b'{}')
        except (ValueError, UnicodeDecodeError):
            self.send_error(400)
            return
        if not isinstance(request, dict):
            self.send_error(400)
            return
        key = self.headers.get('X-Nettest-Request-ID', '')
        mode = self.headers.get('X-Mock-Mode', '')
        with lock:
            count = counts.get(key, 0) + 1
            counts[key] = count
        status = 200
        if mode == 'retry-once' and count % 2 == 1 or mode == 'always-503':
            status = 503
        if mode == 'not-retriable':
            status = 400
        if mode == 'auth' and self.headers.get('Authorization') != 'Bearer nettest-synthetic-backend':
            status = 401
        evidence = {
            'mock': 'nettest-agentgateway',
            'pod': os.environ.get('HOSTNAME', 'local'),
            'request_id': key,
            'attempt': count,
            'request': request,
            'tls': isinstance(self.connection, ssl.SSLSocket),
            'auth_ok': self.headers.get('Authorization') == 'Bearer nettest-synthetic-backend',
            'cache_system': bool(request.get('system') and isinstance(request['system'], list) and request['system'][-1].get('cache_control')),
            'cache_history': bool(len(request.get('messages', [])) > 1 and isinstance(request['messages'][-2].get('content'), list) and request['messages'][-2]['content'][-1].get('cache_control')),
            'cache_last': bool(request.get('messages') and isinstance(request['messages'][-1].get('content'), list) and request['messages'][-1]['content'][-1].get('cache_control')),
            'cache_tools': bool(request.get('tools') and request['tools'][-1].get('cache_control')),
        }
        # Put evidence in provider-native message content, so gateway response
        # conversion cannot discard custom top-level fields or rewrite evidence.
        text = json.dumps(evidence, separators=(',', ':'))
        if self.path.endswith('/messages'):
            body = {'id': 'msg_mock', 'type': 'message', 'role': 'assistant',
                    'model': request.get('model', ''), 'content': [{'type': 'text', 'text': text}],
                    'stop_reason': 'end_turn', 'stop_sequence': None,
                    'usage': {'input_tokens': 10, 'output_tokens': 1}}
        elif self.path.endswith('/completions'):
            body = {'id': 'chatcmpl-mock', 'object': 'chat.completion', 'created': 0,
                    'model': request.get('model', ''),
                    'choices': [{'index': 0, 'message': {'role': 'assistant', 'content': text}, 'finish_reason': 'stop'}],
                    'usage': {'prompt_tokens': 10, 'completion_tokens': 1, 'total_tokens': 11}}
        else:
            body = evidence
        raw = json.dumps(body).encode()
        self.send_response(status)
        self.send_header('Content-Type', 'application/json')
        self.send_header('Content-Length', str(len(raw)))
        self.send_header('X-Mock-Pod', os.environ.get('HOSTNAME', 'local'))
        self.end_headers()
        self.wfile.write(raw)

    def log_message(self, *args):
        pass


def main():
    server = ThreadingHTTPServer(('0.0.0.0', int(os.environ.get('PORT', '8080'))), Handler)
    if os.environ.get('TLS') == 'true':
        context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        context.load_cert_chain('/certs/tls.crt', '/certs/tls.key')
        server.socket = context.wrap_socket(server.socket, server_side=True)
    server.serve_forever()


if __name__ == '__main__':
    main()
