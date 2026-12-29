import unittest

from app import response


class ResponseTests(unittest.TestCase):
    def test_health(self):
        self.assertEqual(response("/health"), (200, b"ok\n"))

    def test_unknown_route(self):
        self.assertEqual(response("/missing"), (404, b"not found\n"))
