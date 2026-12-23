"""Regression cases for early HTTP responses in the application probes."""

import http.client
import unittest
from unittest.mock import Mock

from transport import exchange


class EarlyResponseTests(unittest.TestCase):
    def setUp(self):
        self.conn = Mock(spec=http.client.HTTPConnection)
        self.response = self.conn.getresponse.return_value
        self.response.status = 413

    def send(self, body=b"payload"):
        return exchange(self.conn, "POST", "/upload", body, {})

    def test_normal_response(self):
        self.response.status = 201
        self.assertIs(self.send(), self.response)

    def test_early_error_without_replay(self):
        for error in (BrokenPipeError, ConnectionResetError):
            with self.subTest(error=error):
                self.conn.reset_mock()
                self.conn.request.side_effect = error
                self.assertIs(self.send(), self.response)
                self.conn.request.assert_called_once()
                self.conn.getresponse.assert_called_once()

    def test_missing_response_is_a_failure(self):
        self.conn.request.side_effect = ConnectionResetError
        self.conn.getresponse.side_effect = http.client.RemoteDisconnected
        with self.assertRaises(http.client.RemoteDisconnected):
            self.send()

    def test_interrupted_send_cannot_report_success(self):
        self.conn.request.side_effect = BrokenPipeError
        self.response.status = 201
        with self.assertRaises(BrokenPipeError):
            self.send()

    def test_no_body(self):
        self.conn.request.side_effect = ConnectionResetError
        with self.assertRaises(ConnectionResetError):
            self.send(None)
        self.conn.getresponse.assert_not_called()

    def test_timeout(self):
        self.conn.request.side_effect = TimeoutError
        with self.assertRaises(TimeoutError):
            self.send()
        self.conn.getresponse.assert_not_called()


if __name__ == "__main__":
    unittest.main()
