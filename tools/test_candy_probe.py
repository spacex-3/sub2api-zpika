import unittest
from candy_probe import candy_answer_correct, grade

class CandyTest(unittest.TestCase):
    def test_ranxi_accepted_examples(self):
        for answer in ["21", "21个", "21 颗糖果。", "答案是 21 个糖果。", "最终答案: **21**", "至少需要21个", "最少需要取出21个糖果。", "二十一颗糖果", "２１个", "The answer is 21.", "21 candies"]:
            with self.subTest(answer=answer):
                self.assertTrue(candy_answer_correct(answer))

    def test_ranxi_rejected_examples(self):
        for answer in ["", "20", "121", "210", "21.5", "-21", "21或22", "不是21", "答案不是21个", "21个不够", "错误答案21", "2 1", "2*1", "21/22"]:
            with self.subTest(answer=answer):
                self.assertFalse(candy_answer_correct(answer))

    def test_completion_required(self):
        self.assertEqual(grade("答案是21个。", {"complete": True, "status": "completed"}), "pass")
        self.assertEqual(grade("22", {"complete": True, "status": "completed"}), "incorrect")
        self.assertEqual(grade("", {"complete": True, "status": "completed"}), "unknown")
        for completion in [{}, {"complete": False}, {"complete": True, "status": "incomplete"}]:
            self.assertEqual(grade("21", completion), "unknown")

if __name__ == "__main__":
    unittest.main()
