from odoo.tests import TransactionCase


class TestExample(TransactionCase):
    def test_partner(self):
        self.assertTrue(self.env["res.partner"].search([], limit=1))
