"""Prints an order."""


def lines(order):
    """Return one line for each part, in order of its name."""
    return [f"{n:>5} {name}" for name, n in sorted(order.items())]
