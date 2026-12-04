import nox

nox.options.sessions = ["lint"]

@nox.session(python=["3.12", "3.13"])
def tests(session: nox.Session) -> None:
    session.run("pytest")
