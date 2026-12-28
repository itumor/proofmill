import unittest

from report import lines


class Lines(unittest.TestCase):
    def test_sorted_by_name(self):
        self.assertEqual(lines({"nut": 2, "bolt": 10}), ["   10 bolt", "    2 nut"])
