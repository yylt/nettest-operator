import http.client
import importlib.util
import json
from pathlib import Path
import threading
import unittest
from http.server import ThreadingHTTPServer

spec = importlib.util.spec_from_file_location('mock', Path(__file__).with_name('mock.py'))
mock = importlib.util.module_from_spec(spec)
spec.loader.exec_module(mock)


class MockTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.server = ThreadingHTTPServer(('127.0.0.1', 0), mock.Handler)
        cls.worker = threading.Thread(target=cls.server.serve_forever, daemon=True)
        cls.worker.start()

    @classmethod
    def tearDownClass(cls):
        cls.server.shutdown()
        cls.server.server_close()
        cls.worker.join()

    def request(self, path='/nettest', body=None, **headers):
        conn = http.client.HTTPConnection(*self.server.server_address, timeout=3)
        try:
            conn.request('POST', path, json.dumps(body or {}), headers)
            response = conn.getresponse()
            return response.status, json.loads(response.read())
        finally:
            conn.close()

    def test_retry_and_auth(self):
        headers = {'X-Mock-Mode': 'retry-once', 'X-Nettest-Request-ID': 'retry'}
        for expected in [503, 200, 503, 200]:
            self.assertEqual(self.request(**headers)[0], expected)
        self.assertEqual(self.request(**{'X-Mock-Mode': 'auth'})[0], 401)
        status, evidence = self.request(**{'X-Mock-Mode': 'auth', 'Authorization': 'Bearer nettest-synthetic-backend'})
        self.assertEqual(status, 200)
        self.assertTrue(evidence['auth_ok'])
        self.assertNotIn('Authorization', evidence)

    def test_provider_evidence(self):
        status, response = self.request('/v1/chat/completions', {'model': 'upstream-a'})
        self.assertEqual(status, 200)
        evidence = json.loads(response['choices'][0]['message']['content'])
        self.assertEqual(evidence['request']['model'], 'upstream-a')
        self.assertEqual(evidence['mock'], 'nettest-agentgateway')

    def test_anthropic_cache_evidence(self):
        marker = {'type': 'ephemeral'}
        body = {'system': [{'type': 'text', 'text': 'system', 'cache_control': marker}],
                'messages': [{'role': 'assistant', 'content': [{'type': 'text', 'text': 'history', 'cache_control': marker}]},
                             {'role': 'user', 'content': [{'type': 'text', 'text': 'last'}]}],
                'tools': [{'name': 'test', 'cache_control': marker}]}
        status, response = self.request('/v1/messages', body)
        self.assertEqual(status, 200)
        evidence = json.loads(response['content'][0]['text'])
        self.assertTrue(evidence['cache_system'])
        self.assertTrue(evidence['cache_history'])
        self.assertTrue(evidence['cache_tools'])
        self.assertFalse(evidence['cache_last'])


if __name__ == '__main__':
    unittest.main()
