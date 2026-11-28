![MDBList Nexus - Silo Plugin](assets/banner.png)

# MDBList Nexus for Silo Server

A community plugin for [Silo Server](https://siloserver.org) that synchronizes your private, unlisted, and public [MDBList](https://mdblist.com) lists directly into dedicated Silo collections — automatically, accurately, and without ever touching unrelated collections.

> **MDBList Patron Requirement:** **MDBList Nexus** is built exclusively for **MDBList Patrons / Supporters** (**Basic**, **Standard**, **Plus**, or **VIP** tiers on [MDBList.com](https://docs.mdblist.com/docs/supporter)).  
> *Disclaimer: The developers of MDBList Nexus have no affiliation with MDBList.com.*

---

## Why Use MDBList Nexus?

Most **Static**, **Dynamic**, **AI**, **Feed**, **Liked**, and **External** MDBLists contain movies and shows that are not yet in your Silo library.

Instead of requiring manual re-syncs whenever you add new media, **MDBList Nexus** continuously keeps your collections in sync with your library:
* **Automatic Collection Updates as Your Library Grows:** Whenever new movies or episodes are added to Silo, the plugin automatically checks your active lists and adds newly matched titles to your Silo collections.
* **Private & Unlisted List Support:** Connects via your personal MDBList API key to synchronize **Private** and **Unlisted** lists alongside **Public** lists.
* **Zero Empty Clutter:** Enable **Hide when empty** on any list to keep collections with `0` local matches hidden in Silo until matching media arrives.

---

## Collection Behavior & Transparency

* **Non-Destructive by Design:** MDBList Nexus never modifies your existing Silo collections — it only updates collections it created and actively manages. If you disable syncing for a list, the collection remains intact in Silo, where you can either keep it as an unsynced collection or delete it directly from the plugin interface.
* **Managed Collection Contents:** Do not manually add or remove titles inside synced collections within Silo, as manual item changes will be overwritten the next time MDBList Nexus runs.
* **Transparency & Pre-Release Notice:** This is a community-developed plugin. While it has been tested, bugs or unexpected behavior may still occur, and Silo Server itself is currently pre-release software. Always maintain regular backups and use this plugin at your own risk. The codebase has been refactored and audited with generative AI and is open for anyone to inspect at [github.com/spaceabovethetrees/silo-plugin-mdblist-nexus](https://github.com/spaceabovethetrees/silo-plugin-mdblist-nexus).
* **Feedback & Bug Reports:** If you run into any issues or have feature suggestions, please use the built-in **Report Bug or Request Feature** tool in the plugin interface and include clear, detailed feedback.

---

## Key Features

### Comprehensive MDBList Support
* **All List Categories:** Syncs your own **Dynamic**, **AI**, **Static**, and **Feed** lists alongside **Liked** and **External** lists.
* **Full Visibility & Media Coverage:** Supports **Private**, **Unlisted**, and **Public** lists across Movies, TV Shows, and mixed lists with automatic pagination for large lists.
* **Opt-In List Discovery:** Discovers all lists from your MDBList account with sync **Disabled** by default — only the lists you explicitly enable are synced into Silo.
* **Minimal MDBList API Usage & Live Quota Tracking:** Uses minimal API requests per sync (proportional only to your active synced lists) and displays real-time MDBList API plan usage, remaining requests, and quota reset timers in the dashboard.

### Per-List Controls & Smart Collection Management
* **Target Library Mapping:** Map each list to **All Libraries** or choose specific Movie and TV libraries in Silo.
* **Custom Collection Titles, Descriptions & Collision Protection:** Override any MDBList name with a custom Silo collection title (with automatic `<Title> (#<ListID>)` collision resolution), and freely edit or clear collection descriptions in either Silo or the plugin UI with two-way sync.
* **Keep MDBList Order:** Optionally enable **Keep MDBList order** to preserve the exact item ranking from MDBList inside your Silo collection (up to 200 matched titles per Silo collection).
* **Hide Empty Collections:** Automatically hide a collection in Silo when `0` items match your local libraries, and make it visible again automatically when matching media is added.
* **ID-Based Matching & Clean Removal:** Matches movies and shows via **TMDb**, **TVDb**, and **IMDb** IDs without duplicates, and lets you delete the linked Silo collection when disabling a rule.

### Flexible Automation & Sync Triggers
* **Automatic Sync on New Media:** Automatically updates your active collections when new movies or episodes are added to Silo (toggleable in the plugin header).
* **Configurable Schedules:** Adjust the sync interval directly in the plugin UI (**Manual only**, **30 min**, **1h**, **2h**, **3h**, **4h**, **5h**, **6h**, **12h**, or **24h**).
* **On-Demand Control:** Trigger a full sync of all active rules or run a single-list **Sync now** at any time.

### Native Silo Web UI & 37 Languages
* **Seamless Integration:** Automatically matches Silo's **Dark** and **Light** themes and includes live search plus filtering by list category, sync status, and privacy.
* **Localized in 37 Languages:** Automatically follows your Silo profile language:
  English (`en`), Dansk (`da`), Svenska (`sv`), Norsk bokmål (`nb`), Deutsch (`de`), Nederlands (`nl`), Français (`fr`), Español (`es`), Português (Brasil) (`pt-BR`), Português (Portugal) (`pt-PT`), Italiano (`it`), Català (`ca`), Polski (`pl`), Čeština (`cs`), Slovenčina (`sk`), Slovenščina (`sl`), Hrvatski (`hr`), Magyar (`hu`), Română (`ro`), Български (`bg`), Ελληνικά (`el`), Türkçe (`tr`), Русский (`ru`), Українська (`uk`), Suomi (`fi`), Eesti (`et`), Latviešu (`lv`), Lietuvių (`lt`), 日本語 (`ja`), 한국어 (`ko`), 简体中文 (`zh-Hans`), 繁體中文 (`zh-Hant`), Tiếng Việt (`vi`), ไทย (`th`), Bahasa Indonesia (`id`), Bahasa Melayu (`ms`), and العربية (`ar`).

### Built-In Diagnostics & Privacy-First Issue Reporting
* **7-Day Rolling Debug Log:** Inspect logs directly in the UI with level filtering (`Info`, `Warnings`, `Errors`), keyword search, and `.log` or `.json` export.
* **One-Click Anonymized Bug & Feature Reporting:** Built-in GitHub issue assistant that automatically redacts API keys, list names, collection IDs, server URLs, and IP addresses from the last 24 hours of logs before copying your report.

---

## Installation

1. Open your **Silo Server** web interface and navigate to **Admin → Integrations → Plugins → Repositories**.
2. Add the repository URL:
```text
[https://raw.githubusercontent.com/spaceabovethetrees/silo-plugins/main/repository.json](https://raw.githubusercontent.com/spaceabovethetrees/silo-plugins/main/repository.json)
```
3. Locate **MDBList Nexus** in the plugin catalog and click **Install**.

### Supported Platforms
* `linux/amd64`
* `linux/arm64`
* `darwin/arm64`
* `windows/amd64`

---

## Configuration

1. Open **MDBList Nexus → Settings** in Silo Server and enter:
   * **MDBList API Key:** Found in your [MDBList Preferences](https://mdblist.com/preferences/#api).
   * **Silo Admin API Key:** Generated in Silo Server under **Admin → Sign-In & Security → API Keys**.
2. Save your settings and open **MDBList Nexus** from the Silo admin sidebar.
3. Enable the lists you want to sync, select your target libraries, and click **Sync active now**.

---

## License

Released under the [MDBList Nexus Source-Available License (v1.0)](LICENSE). Unmodified official releases are free to use for personal or internal use, while public forks and modified redistributions are prohibited without prior written permission.
