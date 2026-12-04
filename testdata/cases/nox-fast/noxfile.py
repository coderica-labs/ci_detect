import nox


@nox.session
def unit_tests(session: nox.Session) -> None:
    session.run("pytest", "-m", "unit")
