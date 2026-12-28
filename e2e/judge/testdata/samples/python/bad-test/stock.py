"""Keeps count of what is in the store."""


def missing(wanted, have):
    """Return what has to be ordered, by name."""
    return {name: n - have.get(name, 0) for name, n in wanted.items() if n >= have.get(name, 0)}
