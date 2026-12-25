# Odoo runs addon tests in a server against a database, for example
# odoo -d <database> -i <addon> --test-enable --stop-after-init.
# The database is the caller's choice and the addon name is the directory
# name, so the catalogue proposes no test command for an addon.
{
    "name": "Example Addon",
    "version": "19.0.1.0.0",
    "depends": ["base"],
    "license": "LGPL-3",
}
