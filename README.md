![Nexus - Silo Plugin](assets/banner.png)

# Nexus - Silo Plugin
**Sync & Automate for Silo Server**

A community plugin for [Silo Server](https://siloserver.org) that synchronizes your private, unlisted, and public [MDBList](https://mdblist.com) lists directly into dedicated Silo collections — automatically, accurately, and without ever touching unrelated collections.

> **MDBList Patron Requirement:** The **MDBList** integration in **Nexus** is built exclusively for **MDBList Patrons / Supporters** (**Basic**, **Standard**, **Plus**, or **VIP** tiers on [MDBList.com](https://docs.mdblist.com/docs/supporter)).  
> *Disclaimer: The developers of Nexus have no affiliation with MDBList.com.*

---

## Why Use Nexus?

Most **Static**, **Dynamic**, **AI**, **Feed**, **Liked**, and **External** MDBLists contain movies and shows that are not yet in your Silo library.

Instead of requiring manual re-syncs whenever you add new media, **Nexus** continuously keeps your collections in sync with your library:
* **Automatic Collection Updates as Your Library Grows:** Whenever new movies or episodes are added to Silo, Nexus automatically checks your active lists and adds newly matched titles to your Silo collections.
* **Private & Unlisted List Support:** Connects via your personal MDBList API key to synchronize **Private** and **Unlisted** lists alongside **Public** lists.
* **Zero Empty Clutter:** Enable **Hide when empty** on any list to keep collections with `0` local matches hidden in Silo until matching media arrives.

---

## Collection Behavior & Transparency

* **Non-Destructive by Design:** Nexus never modifies your existing Silo collections — it only updates collections it created and actively manages. If you disable syncing for a list, the collection remains intact in Silo, where you can either keep it as an unsynced collection or delete it directly from the Nexus interface.
* **Managed Collection Contents:** Do not manually add or remove titles inside synced collections within Silo, as manual item changes will be overwritten the next time Nexus runs.
* **Transparency & Pre-Release Notice:** **Nexus** is a solo-developed, source-available plugin by `spaceabovethetrees`. While it has been tested, bugs or unexpected behavior may still occur, and Silo Server itself is currently pre-release software. Always maintain regular backups and use this plugin at your own risk. The repository is public so anyone can audit every line of code for privacy and security transparency at [github.com/spaceabovethetrees/nexus-silo-plugin](https://github.com/spaceabovethetrees/nexus-silo-plugin) (refactored and audited with generative AI).
* **Feedback & Bug Reports (Issues Only):** External Pull Requests, public forks, and modified builds are not permitted or accepted. For bug reports or feature requests, please use the built-in **Report Bug or Request Feature** tool in the Nexus interface or open an entry via [GitHub Issues](https://github.com/spaceabovethetrees/nexus-silo-plugin/issues).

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
https://raw.githubusercontent.com/spaceabovethetrees/silo-plugins/main/repository.json
```
3. Locate **Nexus** in the plugin catalog and click **Install**.

### Supported Platforms
* `linux/amd64`
* `linux/arm64`
* `darwin/arm64`
* `windows/amd64`

---

## Configuration

1. In Silo Server, go to **Admin → Integrations → Plugins → Nexus** and enter:
   * **MDBList API Key (Required)** (from `mdblist.com/preferences/#api`)
   * **Silo Admin API Key (Required)** (generated under **Admin → Sign-In & Security → API Keys**)
   * **TMDB API Key (Optional)** (v3 API Key from `themoviedb.org/settings/api` for textless collection covers and HD widescreen backdrops)
2. Save your settings and open **Nexus** in the Silo admin sidebar to fetch your lists and enable the ones you want to sync.
3. Sync runs automatically every **24 hours** by default — you can configure a more frequent schedule directly inside **Nexus** under **Tasks**.

---

## License

Released as a solo-developed, source-available project under the [Nexus Source-Available License (v1.0)](LICENSE). The repository is public so users can audit every line of code for privacy and security transparency, and unmodified official releases are free to use for personal or internal use. Public forks, code modifications, derivative works, redistributions, and Pull Requests are not permitted or accepted; bug reports and feature requests are welcome exclusively via [GitHub Issues](https://github.com/spaceabovethetrees/nexus-silo-plugin/issues).
