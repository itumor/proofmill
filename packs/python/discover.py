"""Runs unittest on one folder. The repo and its src folder can be imported, but only after the
test runner is loaded, so that no file of the repo takes its place."""
import os, sys, unittest

sys.path[:0] = [d for d in (os.getcwd(), os.path.join(os.getcwd(), "src")) if os.path.isdir(d)]
unittest.main(module=None, argv=["unittest", "discover", "-v", "-s", sys.argv[1], "-t", sys.argv[1]])
