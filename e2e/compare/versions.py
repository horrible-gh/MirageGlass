"""Print the installed version of every package named on the command line."""

import sys
from importlib.metadata import version

for name in sys.argv[1:]:
    print(version(name))
