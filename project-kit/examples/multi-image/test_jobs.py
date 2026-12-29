import unittest

from services.api.api import response
from services.worker.worker import parse_job


class JobTests(unittest.TestCase):
    def test_api_serves_a_job_the_worker_accepts(self):
        status, body = response("/jobs/next")
        self.assertEqual(status, 200)
        self.assertEqual(parse_job(body), "reindex")

    def test_worker_rejects_unknown_job(self):
        with self.assertRaisesRegex(ValueError, "unexpected job"):
            parse_job(b"unknown\n")
