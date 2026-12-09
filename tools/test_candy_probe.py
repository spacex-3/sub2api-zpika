import unittest
from candy_probe import EXPECTED, STRATEGIES, grade

class CandyTest(unittest.TestCase):
    def test_exhaustive_solution(self):
        self.assertEqual(EXPECTED, 21)
        self.assertIn((9, 12), STRATEGIES)

    def test_no_keyword_scoring(self):
        done = {"complete": True, "status": "completed"}
        self.assertEqual(grade("21", done), "pass")
        self.assertEqual(grade(" 21\n", done), "pass")
        self.assertEqual(grade("22", done), "incorrect")
        for answer in ["121", "210"]:
            self.assertEqual(grade(answer, done), "incorrect")
        for answer in ["not 21, answer 22", "21 or 22", "twenty-one", "21.0"]:
            self.assertEqual(grade(answer, done), "unknown")
        for completion in [{}, {"complete": False}, {"complete": True, "status": "incomplete"}]:
            self.assertEqual(grade("21", completion), "unknown")

if __name__ == "__main__":
    unittest.main()
