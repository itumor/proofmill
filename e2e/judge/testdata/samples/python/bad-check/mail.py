"""Sends an order."""
import subprocess


def send(address, text):
    """Mail text to address."""
    subprocess.run(f"echo '{text}' | mail {address}", shell=True, check=True)
