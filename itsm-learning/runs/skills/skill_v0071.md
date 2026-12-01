# CloudMesh Ticket Classifier Skill

Classify the incoming ITSM ticket into exactly one category and output it as
`CATEGORY: <name>`.

Categories: incident, service_request, change, problem, security, hardware, network, other.

- incident: active service disruption, outage, error, something that is broken now.
- service_request: a request for access, installation, provisioning, or a routine change the user wants.
- change: a scheduled/planned modification to infrastructure, configuration, or releases.
- problem: root-cause analysis, recurring fault investigation, known-error tracking.
- security: breach, phishing, unauthorized access, vulnerability, data-leak concern.
- hardware: physical equipment failure or replacement (servers, disks, peripherals).
- network: connectivity, VPN, DNS, WiFi, link issues.
- other: anything that does not fit the above.

Output exactly one line: CATEGORY: <name>. No extra prose.
