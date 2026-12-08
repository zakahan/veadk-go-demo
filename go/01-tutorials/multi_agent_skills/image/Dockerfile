FROM enterprise-public-ap-southeast-1.cr.volces.com/vefaas-public/agentkit-sandbox:all-in-one-1.1.3
# Keep the base image's /opt/gem/run.sh entrypoint; sync runs only when an Agent is entered.
RUN python3 -m pip install --no-cache-dir tos==2.9.3
COPY sync_skills.py /opt/agentkit-demo/sync_skills.py
RUN chmod 0755 /opt/agentkit-demo && chmod 0644 /opt/agentkit-demo/sync_skills.py
