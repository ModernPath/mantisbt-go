# Target application

The [target architecture draft](../README.md#architecture) proposes one Go application with domain services, browser and API adapters, and PostgreSQL. It describes the package layout, data ownership, and the issue-reporting slice that will exercise the boundaries.

Open the [interactive HTML prototype](prototype/index.html) in a browser. Start on MAN-142, choose **Review with AI**, inspect MAN-137, then choose **Link duplicate** and check Activity. You can also report a new issue, search existing ones, and change an issue's status. The prototype uses synthetic issues, browser-local state, and simulated AI. Use **Reset demo** to restore the initial fixture before a walkthrough.

The [API and services plan](../README.md#domain-mapping) maps each prototype interaction to its Go service and proposed HTTP contract.
