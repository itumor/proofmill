import unittest

from stock import missing


class Missing(unittest.TestCase):
    def test_orders_the_difference(self):
        self.assertEqual(missing({"nut": 5, "bolt": 2}, {"nut": 3}), {"nut": 2, "bolt": 2})

    def test_nothing_to_order(self):
        self.assertEqual(missing({"nut": 5}, {"nut": 5}), {})
