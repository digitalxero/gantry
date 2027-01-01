"""Draft review must preserve Conventional Commit validation."""
import unittest
from unittest.mock import patch

import check


class Titles(unittest.TestCase):
    def test_draft_and_ready_titles_accept_the_same_conventional_subject(self):
        for title in ("feat(site): add analytics", "Draft: feat(site): add analytics"):
            with self.subTest(title=title), patch.object(check, "git", side_effect=["a" * 40, "b" * 40, ""]):
                check.check(base="main", title=title)

    def test_draft_prefix_does_not_allow_a_nonconventional_title(self):
        for title in ("Draft: add analytics", "Draft: ", "Draft: Draft: feat: add analytics"):
            with self.subTest(title=title), patch.object(check, "git") as git:
                with self.assertRaisesRegex(ValueError, "Conventional Commit"):
                    check.check(base="main", title=title)
                git.assert_not_called()

    def test_commit_subjects_cannot_have_a_draft_prefix(self):
        with patch.object(check, "git", side_effect=["a" * 40, "b" * 40, "c" * 40, "Draft: feat: add analytics"]):
            with self.assertRaisesRegex(ValueError, "Nonconventional new commits"):
                check.check(base="main", title="Draft: feat(site): add analytics")
